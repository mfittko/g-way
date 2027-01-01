//go:build !postgres

package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestServerStopsAfterSIGTERM runs the server in child processes, because the signal ends them.
func TestServerStopsAfterSIGTERM(t *testing.T) {
	const childMarker = "LLM_PROXY_TEST_STOP_CHILD"
	stop := func() { _ = syscall.Kill(os.Getpid(), syscall.SIGTERM) }
	switch os.Getenv(childMarker) {
	case "starting": // Redis is the last connection before the HTTP server, and this one never answers
		redis, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Setenv("LLM_PROXY_EVENT_BUS", "redis-streams")
		t.Setenv("REDIS_ADDR", redis.Addr().String())
		go func() {
			_, _ = redis.Accept()
			stop()
		}()
		runServerForeground()
		return
	case "running":
		go func() {
			for {
				if resp, err := http.Get("http://" + os.Getenv("LISTEN_ADDR") + "/health"); err == nil {
					_ = resp.Body.Close()
					stop()
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		runServerForeground()
		return
	}

	run := func(t *testing.T, mode string) (*os.ProcessState, string) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := listener.Addr().String()
		require.NoError(t, listener.Close())
		execPath, err := os.Executable()
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		child := exec.CommandContext(ctx, execPath, "-test.run=^TestServerStopsAfterSIGTERM$")
		child.Dir = t.TempDir() // holds no .env file
		child.Env = []string{
			childMarker + "=" + mode,
			"LISTEN_ADDR=" + addr,
			"MANAGEMENT_TOKEN=invented-management-token",
			"LLM_PROXY_EVENT_BUS=in-memory",
			"DATABASE_PATH=" + filepath.Join(child.Dir, "test.db"),
		}
		out, _ := child.CombinedOutput()
		require.NoError(t, ctx.Err(), "the server did not exit:\n%s", out)
		return child.ProcessState, string(out)
	}

	t.Run("before the HTTP server starts", func(t *testing.T) {
		state, out := run(t, "starting")
		status := state.Sys().(syscall.WaitStatus)
		assert.True(t, status.Signaled() && status.Signal() == syscall.SIGTERM, "%s, output:\n%s", state, out)
	})
	t.Run("after the start", func(t *testing.T) {
		state, out := run(t, "running")
		assert.Zero(t, state.ExitCode(), "output:\n%s", out)
		assert.Contains(t, out, "Server exited gracefully")
	})
}
