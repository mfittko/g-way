//go:build !postgres && !mysql

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_FileModes(t *testing.T) {
	const oldContent = "{\"old\":true}\n"
	files := []string{"events.jsonl", "server.log", "audit.log", "proxy.db"}

	tests := []struct {
		name     string
		existing bool // the files exist with mode 0644
		want     fs.FileMode
	}{
		{name: "new files", want: 0600},
		{name: "existing files", existing: true, want: 0640},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer syscall.Umask(syscall.Umask(0022)) // the child inherits it
			child := newCLIChild(t, []string{
				"LISTEN_ADDR=127.0.0.1:0",
				"MANAGEMENT_TOKEN=" + managementTokenMarker,
				"LLM_PROXY_EVENT_BUS=in-memory",
				"DB_DRIVER=sqlite",
				"DATABASE_PATH=proxy.db",
				"AUDIT_LOG_FILE=audit.log",
			}, "server", "--file-event-log", "events.jsonl", "--log-file", "server.log")
			if tt.existing {
				for _, name := range files {
					content := oldContent
					if name == "proxy.db" {
						content = "" // SQLite accepts only an empty file or a database
					}
					path := filepath.Join(child.Dir, name)
					require.NoError(t, os.WriteFile(path, []byte(content), 0600))
					require.NoError(t, os.Chmod(path, 0644))
				}
			}

			require.NoError(t, child.Start())
			require.Eventually(t, func() bool {
				content, _ := os.ReadFile(filepath.Join(child.Dir, "server.log")) // the server creates it later
				return strings.Contains(string(content), "Server started")
			}, 30*time.Second, 20*time.Millisecond, "the server did not start")

			for _, name := range files {
				info, err := os.Stat(filepath.Join(child.Dir, name))
				require.NoError(t, err)
				assert.Equal(t, tt.want, info.Mode(), "mode of %s", name)
				if tt.existing && name != "proxy.db" {
					content, err := os.ReadFile(filepath.Join(child.Dir, name))
					require.NoError(t, err)
					assert.True(t, strings.HasPrefix(string(content), oldContent), "%s lost its content", name)
				}
			}
		})
	}
}
