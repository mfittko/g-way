package server

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// notReached is a limit that must not end a call in a test.
	notReached = time.Minute
	// testGuard ends a test that hangs. It is far above every limit under test.
	testGuard = 10 * time.Second
)

// timeoutProxy is a proxy behind the http.Server of the production code on a real connection.
type timeoutProxy struct {
	*configuredProxy
	addr string
}

func newTimeoutProxy(t *testing.T, serverLimit, idleLimit time.Duration, upstream http.HandlerFunc) *timeoutProxy {
	t.Helper()
	upstreamServer := httptest.NewServer(upstream)
	t.Cleanup(upstreamServer.Close)
	configPath := filepath.Join(t.TempDir(), "api_providers.yaml")
	require.NoError(t, os.WriteFile(configPath, fmt.Appendf(nil, `
default_api: local
apis:
  local:
    base_url: %s
    allowed_endpoints: [/v1/test]
    allowed_methods: [GET, POST]
    timeouts:
      request: %s
      flush_interval: 10ms
`, upstreamServer.URL, idleLimit), 0o600))

	p := &timeoutProxy{configuredProxy: newConfiguredProxy(t, map[string]string{
		"API_CONFIG_PATH": configPath,
		"REQUEST_TIMEOUT": serverLimit.String(),
	})}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p.addr = listener.Addr().String()
	go func() { _ = p.server.Serve(listener) }()
	t.Cleanup(func() { _ = p.server.Close() })
	return p
}

// open sends a request for /v1/test and returns the response with an unread body.
func (p *timeoutProxy) open(method, body string) *http.Response {
	p.t.Helper()
	req, err := http.NewRequest(method, "http://"+p.addr+"/v1/test", strings.NewReader(body))
	require.NoError(p.t, err)
	req.Header.Set("Authorization", "Bearer "+p.token)
	client := &http.Client{Transport: &http.Transport{}, Timeout: testGuard}
	p.t.Cleanup(client.CloseIdleConnections)
	res, err := client.Do(req)
	require.NoError(p.t, err)
	p.t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

// dial opens a raw connection that fails its reads after testGuard.
func (p *timeoutProxy) dial() net.Conn {
	p.t.Helper()
	conn, err := net.Dial("tcp", p.addr)
	require.NoError(p.t, err)
	p.t.Cleanup(func() { _ = conn.Close() })
	require.NoError(p.t, conn.SetReadDeadline(time.Now().Add(testGuard)))
	return conn
}

// rawRequest is the header of a request for the raw connection of dial.
func (p *timeoutProxy) rawRequest(method, path, extraHeaders string) string {
	return method + " " + path + " HTTP/1.1\r\nHost: proxy.test\r\nAuthorization: Bearer " + p.token + "\r\n" + extraHeaders + "\r\n"
}

func waitFor(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(testGuard):
		t.Fatalf("%s did not happen within %s", what, testGuard)
	}
}

// sendEvent writes one server-sent event and flushes it.
func sendEvent(w http.ResponseWriter, data string) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "data: "+data+"\n\n")
	w.(http.Flusher).Flush()
}

func TestTimeouts_ActiveStreamArrivesComplete(t *testing.T) {
	const (
		serverLimit = 400 * time.Millisecond
		idleLimit   = 900 * time.Millisecond
		interval    = 100 * time.Millisecond
		events      = 12 // more than idleLimit in total
	)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			p := newTimeoutProxy(t, serverLimit, idleLimit, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				for i := range events {
					sendEvent(w, fmt.Sprint(i))
					time.Sleep(interval)
				}
			})
			body := ""
			if method == http.MethodPost {
				body = `{"stream":true}`
			}
			var want strings.Builder
			for i := range events {
				_, _ = fmt.Fprintf(&want, "data: %d\n\n", i)
			}

			start := time.Now()
			res := p.open(method, body)
			got, err := io.ReadAll(res.Body)
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, res.StatusCode)
			assert.Equal(t, want.String(), string(got))
			assert.Greater(t, time.Since(start), idleLimit)
		})
	}
}

func TestTimeouts_FirstChunkArrivesBeforeSecondIsSent(t *testing.T) {
	confirmed := make(chan struct{})
	p := newTimeoutProxy(t, notReached, 900*time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
		sendEvent(w, "first")
		select {
		case <-confirmed:
			sendEvent(w, "second")
		case <-r.Context().Done():
		}
	})

	res := p.open(http.MethodPost, `{"stream":true}`)
	first := make([]byte, len("data: first\n\n"))
	_, err := io.ReadFull(res.Body, first)
	require.NoError(t, err)
	assert.Equal(t, "data: first\n\n", string(first))
	close(confirmed)
	rest, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Equal(t, "data: second\n\n", string(rest))
}

func TestTimeouts_LateNonStreamedAnswerArrivesComplete(t *testing.T) {
	const serverLimit = 200 * time.Millisecond
	answer := strings.Repeat("a", 256*1024)
	p := newTimeoutProxy(t, serverLimit, 950*time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * serverLimit)
		_, _ = io.WriteString(w, answer)
	})

	res := p.open(http.MethodPost, `{}`)
	got, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.True(t, answer == string(got), "got %d of %d bytes", len(got), len(answer))
}

func TestTimeouts_SilentStreamIsCut(t *testing.T) {
	canceled := make(chan struct{})
	p := newTimeoutProxy(t, notReached, 300*time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server sees a disconnect only after the body
		sendEvent(w, "only")
		<-r.Context().Done()
		close(canceled)
	})

	res := p.open(http.MethodPost, `{"stream":true}`)
	got, err := io.ReadAll(res.Body)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(t, "data: only\n\n", string(got))
	waitFor(t, canceled, "the cancellation of the upstream request")
}

func TestTimeouts_ClientThatStopsReadingIsCut(t *testing.T) {
	canceled, returned := make(chan struct{}), make(chan struct{})
	p := newTimeoutProxy(t, notReached, 300*time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
		block := make([]byte, 64*1024)
		for r.Context().Err() == nil {
			if _, err := w.Write(block); err != nil {
				break
			}
		}
		<-r.Context().Done()
		close(canceled)
	})
	next := p.server.Handler
	p.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		next.ServeHTTP(w, r)
	})

	_, err := io.WriteString(p.dial(), p.rawRequest(http.MethodGet, "/v1/test", ""))
	require.NoError(t, err)
	waitFor(t, canceled, "the cancellation of the upstream request")
	waitFor(t, returned, "the return of the handler")
}

func TestTimeouts_SlowRequestBodyEndsAfterServerLimit(t *testing.T) {
	const serverLimit = 400 * time.Millisecond
	p := newTimeoutProxy(t, serverLimit, notReached, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	})
	start := time.Now()
	conn := p.dial()
	_, err := io.WriteString(conn, p.rawRequest(http.MethodPost, "/v1/test", "Content-Length: 1000000\r\n"))
	require.NoError(t, err)
	go func() {
		// One byte per interval: the client is never idle, and the body never ends.
		for {
			if _, err := conn.Write([]byte("a")); err != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()

	// The server closes the connection. The late bytes of the client can turn this into a reset.
	_, err = io.Copy(io.Discard, conn)
	require.NotErrorIs(t, err, os.ErrDeadlineExceeded, "the connection is still open")
	assert.GreaterOrEqual(t, time.Since(start), serverLimit)
}

func TestTimeouts_OtherRoutesKeepServerLimit(t *testing.T) {
	const (
		serverLimit = 300 * time.Millisecond
		idleLimit   = 900 * time.Millisecond
	)
	for _, afterProxyCall := range []bool{false, true} {
		t.Run(fmt.Sprintf("after a proxy call on the connection %t", afterProxyCall), func(t *testing.T) {
			p := newTimeoutProxy(t, serverLimit, idleLimit, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, "answer")
			})
			p.handler.(*http.ServeMux).HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(serverLimit + 200*time.Millisecond) // less than idleLimit
				_, _ = io.WriteString(w, "too late")
			})
			conn := p.dial()
			reader := bufio.NewReader(conn)

			if afterProxyCall {
				_, err := io.WriteString(conn, p.rawRequest(http.MethodGet, "/v1/test", ""))
				require.NoError(t, err)
				res, err := http.ReadResponse(reader, nil)
				require.NoError(t, err)
				body, err := io.ReadAll(res.Body)
				require.NoError(t, err)
				require.Equal(t, "answer", string(body))
			}

			_, err := io.WriteString(conn, p.rawRequest(http.MethodGet, "/slow", ""))
			require.NoError(t, err)
			res, err := http.ReadResponse(reader, nil)
			if err == nil {
				_ = res.Body.Close()
			}
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		})
	}
}
