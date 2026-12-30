package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"
)

// helper to create a ReadCloser from bytes
type nopReadCloser struct{ *bytes.Reader }

func (n nopReadCloser) Close() error { return nil }

func TestStreamingCapture_Read_FinalizeOnEOF(t *testing.T) {
	src := nopReadCloser{bytes.NewReader([]byte("hello world"))}
	var got []byte
	sc := newStreamingCapture(src, 0, func(b []byte) { got = append([]byte(nil), b...) })

	buf := make([]byte, 64)
	for {
		_, err := sc.Read(buf)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("unexpected read error: %v", err)
		}
	}
	if string(got) != "hello world" {
		t.Fatalf("unexpected captured: %q", string(got))
	}
}

func TestStreamingCapture_CloseBeforeEOFDiscards(t *testing.T) {
	calls := 0
	sc := newStreamingCapture(nopReadCloser{bytes.NewReader([]byte("abcdef"))}, 0, func([]byte) { calls++ })
	_, err := sc.Read(make([]byte, 3))
	require.NoError(t, err)
	require.NoError(t, sc.Close())
	_, err = io.ReadAll(sc)
	require.NoError(t, err)
	require.Zero(t, calls)
}

func TestStreamingCapture_FinalizeOnce(t *testing.T) {
	calls := 0
	sc := newStreamingCapture(nopReadCloser{bytes.NewReader([]byte("abcdef"))}, 0, func([]byte) { calls++ })
	for range 2 { // the second pass reads only io.EOF
		_, err := io.ReadAll(sc)
		require.NoError(t, err)
	}
	require.NoError(t, sc.Close())
	require.Equal(t, 1, calls)
}

func TestStreamingCapture_MaxBytesLimit(t *testing.T) {
	const payload = "0123456789"
	for name, wrap := range map[string]func(io.Reader) io.Reader{
		"EOF after the last bytes": func(r io.Reader) io.Reader { return r },
		"EOF with the last bytes":  iotest.DataErrReader,
	} {
		for limit, want := range map[int64][]string{
			4:  nil,
			9:  nil,
			10: {payload},
			11: {payload},
		} {
			t.Run(fmt.Sprintf("%s, limit %d", name, limit), func(t *testing.T) {
				var got []string
				sc := newStreamingCapture(io.NopCloser(wrap(strings.NewReader(payload))), limit, func(b []byte) { got = append(got, string(b)) })
				var delivered bytes.Buffer
				_, err := io.CopyBuffer(struct{ io.Writer }{&delivered}, struct{ io.Reader }{sc}, make([]byte, 3))
				require.NoError(t, err)
				require.NoError(t, sc.Close())
				require.Equal(t, payload, delivered.String())
				require.Equal(t, want, got)
			})
		}
	}
}

func TestStreamingCapture_BytesWithReadErrorAreDeliveredAndDiscarded(t *testing.T) {
	calls := 0
	// DataErrReader returns the error of the second reader together with the last bytes.
	src := iotest.DataErrReader(io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(io.ErrUnexpectedEOF)))
	sc := newStreamingCapture(io.NopCloser(src), 0, func([]byte) { calls++ })
	buf := make([]byte, 8)
	n, err := sc.Read(buf)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Equal(t, "abc", string(buf[:n]))
	require.NoError(t, sc.Close())
	require.Zero(t, calls)
}

func TestHandler_IncompleteStreamIsNotStored(t *testing.T) {
	const first, complete = "data: one\n\n", "data: one\n\ndata: two\n\n"
	for _, tt := range []struct {
		name        string
		idleLimit   time.Duration
		clientReads func(t *testing.T, body io.ReadCloser)
	}{
		{"client disconnects", time.Minute, func(t *testing.T, body io.ReadCloser) {
			_, err := io.ReadFull(body, make([]byte, len(first)))
			require.NoError(t, err)
			require.NoError(t, body.Close())
		}},
		{"idle limit cuts the stream", time.Second, func(t *testing.T, body io.ReadCloser) {
			got, err := io.ReadAll(body)
			require.Error(t, err)
			require.Equal(t, first, string(got))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) > 1 {
					_, _ = io.WriteString(w, complete)
					return
				}
				_, _ = io.WriteString(w, first)
				_ = http.NewResponseController(w).Flush()
				<-r.Context().Done()
			}))
			defer upstream.Close()
			f := newCacheFixture(t, nil, func(cfg *ProxyConfig) {
				cfg.TargetBaseURL = upstream.URL
				cfg.HTTPCacheStreamResponses = true
				cfg.RequestTimeout = tt.idleLimit
				cfg.FlushInterval = -1
			})
			tokenString := f.newToken("a", 0)
			done := make(chan struct{}, 3)
			handler := f.proxy.Handler()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() { done <- struct{}{} }()
				handler.ServeHTTP(w, r)
			}))
			defer server.Close()
			send := func() *http.Response {
				req, err := http.NewRequest(http.MethodGet, server.URL+"/v1/test", nil)
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+tokenString)
				req.Header.Set("Cache-Control", optIn)
				res, err := server.Client().Do(req)
				require.NoError(t, err)
				return res
			}

			tt.clientReads(t, send().Body)
			<-done
			require.Zero(t, f.proxy.Metrics().CacheStores)

			for _, want := range []string{"", "hit"} {
				res := send()
				got, err := io.ReadAll(res.Body)
				require.NoError(t, err)
				require.NoError(t, res.Body.Close())
				<-done
				require.Equal(t, complete, string(got))
				require.Equal(t, want, res.Header.Get("X-PROXY-CACHE"))
			}
			require.Equal(t, int32(2), calls.Load())
		})
	}
}

// newRawUpstream answers each connection with the raw bytes of one response and closes it.
func newRawUpstream(t *testing.T, response string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if _, err := http.ReadRequest(bufio.NewReader(conn)); err == nil {
				_, _ = io.WriteString(conn, response)
			}
			_ = conn.Close()
		}
	}()
	return "http://" + listener.Addr().String()
}

func TestHandler_ResponseThatEndsWithTheConnectionIsNotStored(t *testing.T) {
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	_, _ = io.WriteString(zw, "answer")
	require.NoError(t, zw.Close())

	for _, tt := range []struct {
		name    string
		method  string
		version string
		headers string
		body    string
		stored  bool
	}{
		{"HTTP/1.1 without length", http.MethodGet, "HTTP/1.1", "Connection: close\r\n", "answer", false},
		{"HTTP/1.0 without length", http.MethodGet, "HTTP/1.0", "", "answer", false},
		{"with length", http.MethodGet, "HTTP/1.1", "Content-Length: 6\r\nConnection: close\r\n", "answer", true},
		{"chunked", http.MethodGet, "HTTP/1.1", "Transfer-Encoding: chunked\r\nConnection: close\r\n", "6\r\nanswer\r\n0\r\n\r\n", true},
		{"decompressed by the transport", http.MethodGet, "HTTP/1.1", "Content-Encoding: gzip\r\nConnection: close\r\n", zipped.String(), true},
		{"gzip cut before the first byte", http.MethodGet, "HTTP/1.1", "Content-Encoding: gzip\r\nConnection: close\r\n", "", false},
		{"HEAD without length", http.MethodHead, "HTTP/1.1", "Connection: close\r\n", "", true},
	} {
		for _, contentType := range []string{"application/json", "text/event-stream"} {
			if tt.method == http.MethodHead && contentType == "text/event-stream" {
				continue // an empty stream is never stored
			}
			t.Run(tt.name+" "+contentType, func(t *testing.T) {
				f := newCacheFixture(t, nil, func(cfg *ProxyConfig) {
					cfg.TargetBaseURL = newRawUpstream(t, fmt.Sprintf("%s 200 OK\r\nCache-Control: %s\r\nContent-Type: %s\r\n%s\r\n%s",
						tt.version, optIn, contentType, tt.headers, tt.body))
					cfg.AllowedMethods = append(cfg.AllowedMethods, http.MethodHead)
					cfg.HTTPCacheStreamResponses = true
				})
				tokenString := f.newToken("a", 0)
				var last *httptest.ResponseRecorder
				for range 2 {
					last = f.send(tt.method, "/v1/test", tokenString, nil)
					require.Equal(t, http.StatusOK, last.Code)
					if tt.body == "" {
						require.Empty(t, last.Body.String())
					} else {
						require.Equal(t, "answer", last.Body.String())
					}
				}
				require.Equal(t, tt.stored, last.Header().Get("X-PROXY-CACHE") == "hit")
				require.Equal(t, tt.stored, f.proxy.Metrics().CacheStores == 1)
			})
		}
	}
}

func TestHandler_HTTP2ResponseWithoutLengthIsStored(t *testing.T) {
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			http.Error(w, "HTTP/2 expected", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", optIn)
		_ = http.NewResponseController(w).Flush() // the length is not known yet
		_, _ = io.Copy(w, strings.NewReader("answer"))
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()
	f := newCacheFixture(t, nil, func(cfg *ProxyConfig) { cfg.TargetBaseURL = upstream.URL })
	f.proxy.proxy.Transport = upstream.Client().Transport
	tokenString := f.newToken("a", 0)
	for _, want := range []string{"stored", "hit"} {
		w := f.send(http.MethodGet, "/v1/test", tokenString, nil)
		require.Equal(t, "answer", w.Body.String())
		require.Equal(t, want, w.Header().Get("X-PROXY-CACHE"))
	}
}
