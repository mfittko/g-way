//go:build !postgres && !mysql

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerAndAdmin_CheckManagementToken(t *testing.T) {
	const weakToken = "QWA1QWB2QWC3QWD" // 15 characters
	const strongToken = "QSA1QSB2QSC3QSD4"
	const refusal = "Failed to load configuration: MANAGEMENT_TOKEN must have at least 16 characters"
	// The listen address is invalid, so a command that accepts the token also exits.
	const badAddr = "invalid-address"
	webDir, err := filepath.Abs(filepath.Join("..", "..", "web"))
	require.NoError(t, err)

	tests := []struct {
		name    string
		env     string // MANAGEMENT_TOKEN in the environment
		envFile string // MANAGEMENT_TOKEN in the .env file
		args    []string
		accept  bool
	}{
		{name: "server, environment", env: weakToken, args: []string{"server", "--addr", badAddr}},
		{name: "server, .env file", envFile: weakToken, args: []string{"server", "--addr", badAddr}},
		{name: "admin, environment", env: weakToken, args: []string{"admin", "--listen", badAddr}},
		{name: "admin, .env file", envFile: weakToken, args: []string{"admin", "--listen", badAddr}},
		{name: "admin, weak flag wins", env: strongToken, args: []string{"admin", "--listen", badAddr, "--management-token", weakToken}},
		{name: "admin, strong flag wins", env: weakToken, args: []string{"admin", "--listen", badAddr, "--management-token", strongToken}, accept: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var env []string
			if tt.env != "" {
				env = append(env, "MANAGEMENT_TOKEN="+tt.env)
			}
			child := newCLIChild(t, env, tt.args...)
			require.NoError(t, os.Symlink(webDir, filepath.Join(child.Dir, "web"))) // the templates of the admin UI
			if tt.envFile != "" {
				require.NoError(t, os.WriteFile(filepath.Join(child.Dir, ".env"), []byte("MANAGEMENT_TOKEN="+tt.envFile+"\n"), 0600))
			}

			out, _ := child.CombinedOutput() // the exit code follows

			assert.Equal(t, 1, child.ProcessState.ExitCode())
			assertNoPart(t, string(out), weakToken, strongToken)
			if tt.accept {
				assert.Contains(t, string(out), "Admin UI server starting")
				assert.NotContains(t, string(out), refusal)
				return
			}
			assert.Contains(t, string(out), refusal)
			assert.Contains(t, string(out), "openssl rand -base64 32")
			assert.NotContains(t, string(out), "Admin UI server starting")
		})
	}
}
