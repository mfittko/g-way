//go:build !postgres && !mysql

package main

import (
	"crypto/tls"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"
)

const (
	redisPasswordMarker = "QRA1QRB2QRC3QRD4"
	redisBusConnected   = "Using Redis Streams event bus"
)

// startWithRedis starts "server" and "dispatcher" with the given variables and waits for the text in their output.
func startWithRedis(t *testing.T, addr, want string, exits bool, env ...string) {
	t.Helper()
	for _, args := range [][]string{{"server"}, {"dispatcher", "--service", "file", "--endpoint", "events.jsonl"}} {
		t.Run(args[0], func(t *testing.T) {
			child := newCLIChild(t, append([]string{
				"LISTEN_ADDR=127.0.0.1:0",
				"MANAGEMENT_TOKEN=invented-environment-token",
				"DB_DRIVER=sqlite",
				"DATABASE_PATH=test.db",
				"REDIS_ADDR=" + addr,
			}, env...), args...)
			outPath := filepath.Join(t.TempDir(), "output")
			outFile, err := os.Create(outPath)
			require.NoError(t, err)
			defer func() { _ = outFile.Close() }()
			child.Stdout, child.Stderr = outFile, outFile
			require.NoError(t, child.Start())
			read := func() string {
				content, err := os.ReadFile(outPath)
				require.NoError(t, err)
				return string(content)
			}
			if exits {
				var exitErr *exec.ExitError
				require.ErrorAs(t, child.Wait(), &exitErr)
				require.Equal(t, 1, exitErr.ExitCode(), read())
				require.Contains(t, read(), want)
			} else {
				require.Eventually(t, func() bool { return strings.Contains(read(), want) }, 30*time.Second, 20*time.Millisecond)
			}
			assertNoPart(t, read(), redisPasswordMarker)
		})
	}
}

// newTLSRedis returns the address of a Redis with TLS and the file with its certificate.
func newTLSRedis(t *testing.T) (string, string) {
	t.Helper()
	certServer := httptest.NewTLSServer(nil)
	defer certServer.Close()
	certFile := filepath.Join(t.TempDir(), "cert.pem")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certServer.Certificate().Raw}), 0o600))
	mr, err := miniredis.RunTLS(&tls.Config{Certificates: certServer.TLS.Certificates})
	require.NoError(t, err)
	t.Cleanup(mr.Close)
	mr.RequireAuth(redisPasswordMarker)
	return mr.Addr(), certFile
}

func TestRedisConnection(t *testing.T) {
	t.Run("user name and password", func(t *testing.T) {
		mr := miniredis.RunT(t)
		mr.RequireUserAuth("app", redisPasswordMarker)
		startWithRedis(t, mr.Addr(), redisBusConnected, false, "REDIS_USERNAME=app", "REDIS_PASSWORD="+redisPasswordMarker)
	})
	t.Run("TLS", func(t *testing.T) {
		addr, certFile := newTLSRedis(t)
		startWithRedis(t, addr, redisBusConnected, false, "REDIS_TLS=true", "REDIS_PASSWORD="+redisPasswordMarker, "SSL_CERT_FILE="+certFile)
	})
}

func TestRedisRefused(t *testing.T) {
	t.Run("wrong password", func(t *testing.T) {
		mr := miniredis.RunT(t)
		mr.RequireAuth("another-password")
		startWithRedis(t, mr.Addr(), "WRONGPASS", true, "REDIS_PASSWORD="+redisPasswordMarker)
	})
	t.Run("untrusted certificate", func(t *testing.T) {
		addr, _ := newTLSRedis(t)
		startWithRedis(t, addr, "certificate", true, "REDIS_TLS=true", "REDIS_PASSWORD="+redisPasswordMarker)
	})
}

func TestRedisTLSValue(t *testing.T) {
	mr := miniredis.RunT(t)
	startWithRedis(t, mr.Addr(), "REDIS_TLS must be true or false", true, "REDIS_TLS=yes", "REDIS_PASSWORD="+redisPasswordMarker)
	require.Zero(t, mr.TotalConnectionCount())
	startWithRedis(t, mr.Addr(), redisBusConnected, false, "REDIS_TLS=")
}
