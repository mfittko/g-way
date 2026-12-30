package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestServerForeground tests the foreground server operation
func TestServerForeground(t *testing.T) {
	// This test is disabled in the automated test environment
	// because it tries to actually start a server.
	t.Skip("Skipping server foreground test")

	// Save original state
	origDaemonMode := daemonMode

	// Override functions that might affect the system
	origOsExit := osExit
	osExit = func(code int) {}

	// Set flags for testing
	daemonMode = false
	serverEnvFile = "non-existent-env-file" // Ensure this doesn't exist

	// Create a temporary database directory
	tempDir, err := os.MkdirTemp("", "llm-proxy-test")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer func() {
		if err := os.RemoveAll(tempDir); err != nil {
			t.Fatalf("Failed to remove temp dir: %v", err)
		}
	}()

	serverDatabasePath = tempDir + "/test.db"

	// Set env vars for testing
	if err := os.Setenv("LISTEN_ADDR", "localhost:8081"); err != nil {
		t.Fatalf("Failed to set LISTEN_ADDR: %v", err)
	}
	if err := os.Setenv("MANAGEMENT_TOKEN", "test-token"); err != nil {
		t.Fatalf("Failed to set MANAGEMENT_TOKEN: %v", err)
	}

	// Run the command in a goroutine with a timeout
	done := make(chan error)
	go func() {
		// This is a hacky way to test the server startup
		// We don't actually want to start a real server in tests
		time.AfterFunc(100*time.Millisecond, func() {
			// Signal to shutdown the server
			p, _ := os.FindProcess(os.Getpid())
			if err := p.Signal(os.Interrupt); err != nil {
				done <- err
				return
			}
		})

		// Call the function
		// Disabled for testing
		// runServerForeground()

		// Signal we're done
		done <- nil
	}()

	// Wait for the test to complete or timeout
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Failed in goroutine: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Test timed out")
	}

	// Restore original state
	daemonMode = origDaemonMode
	osExit = origOsExit
}

func TestCheckFileEventLog(t *testing.T) {
	tests := []struct {
		name, flag, env, bus string
		wantRefusal          bool
	}{
		{"flag with redis-streams", "events.jsonl", "", "redis-streams", true},
		{"variable with redis-streams", "", "events.jsonl", "redis-streams", true},
		{"flag with the default bus", "events.jsonl", "", "", true},
		{"flag with in-memory", "events.jsonl", "", "in-memory", false},
		{"variable with in-memory", "", "events.jsonl", "in-memory", false},
		{"no file event log", "", "", "redis-streams", false},
	}
	origPath, origDaemon, origEnv, origLog, origExit := fileEventLogPath, daemonMode, serverEnvFile, serverLogFile, osExit
	t.Cleanup(func() {
		fileEventLogPath, daemonMode, serverEnvFile, serverLogFile, osExit = origPath, origDaemon, origEnv, origLog, origExit
	})
	serverLogFile = "server.log"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The server reads both variables from its .env file too.
			serverEnvFile = filepath.Join(t.TempDir(), "test.env")
			content := ""
			for name, value := range map[string]string{"FILE_EVENT_LOG": tt.env, "LLM_PROXY_EVENT_BUS": tt.bus} {
				t.Setenv(name, "") // restores the variable after the test
				require.NoError(t, os.Unsetenv(name))
				if value != "" {
					content += name + "=" + value + "\n"
				}
			}
			require.NoError(t, os.WriteFile(serverEnvFile, []byte(content), 0600))
			fileEventLogPath = tt.flag

			if !tt.wantRefusal {
				loadEnvFile(serverEnvFile)
				require.NoError(t, checkFileEventLog())
				return
			}
			for _, daemonMode = range []bool{false, true} {
				var exitCodes []int
				osExit = func(code int) { exitCodes = append(exitCodes, code) }
				runServer(serverCmd, nil)
				assert.Equal(t, []int{1}, exitCodes, "exit codes with daemon=%v", daemonMode)
			}
			err := checkFileEventLog()
			require.Error(t, err)
			for _, want := range []string{"LLM_PROXY_EVENT_BUS=in-memory", "llm-proxy dispatcher --service file --endpoint <path>", "REDIS_CONSUMER_GROUP"} {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

// TestServerDaemon tests the daemon mode operation
func TestServerDaemon(t *testing.T) {
	// Skip this test for now
	t.Skip("Skipping daemon test")
}
