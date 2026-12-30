//go:build !postgres && !mysql

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Invented values. The second letter makes every piece of four characters belong to one marker only.
const (
	managementTokenMarker = "QMA1QMB2QMC3QMD4QME5QM"
	providerKeyMarker     = "QKA1QKB2QKC3QKD4QKE5QK"
	dispatcherKeyMarker   = "QDA1QDB2QDC3QDD4QDE5QD"
	proxyTokenMarker      = "QTA1QTB2QTC3QTD4QTE5QT"
	brokenLineMarker      = "QBA1QBB2QBC3QBD4QBE5QB"
)

// cliChildMarker makes the test binary behave like the llm-proxy binary.
// The daemon inherits it, so "server -d" starts a server and not the tests.
const cliChildMarker = "LLM_PROXY_TEST_CLI_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(cliChildMarker) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// newCLIChild prepares "llm-proxy <args>" with only the given environment in a new directory without a .env file.
// The cleanup stops the child and the processes that it started.
func newCLIChild(t *testing.T, env []string, args ...string) *exec.Cmd {
	t.Helper()
	execPath, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	child := exec.CommandContext(ctx, execPath, args...)
	child.Dir = t.TempDir()
	child.Env = append([]string{cliChildMarker + "=1"}, env...)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	t.Cleanup(func() {
		if child.Process == nil {
			return
		}
		targets := []int{-child.Process.Pid} // the process group, which the daemon inherits
		if content, err := os.ReadFile(filepath.Join(child.Dir, "tmp", "server.pid")); err == nil {
			if pid, err := strconv.Atoi(string(content)); err == nil {
				targets = append(targets, pid)
			}
		}
		for _, target := range targets {
			_ = syscall.Kill(target, syscall.SIGKILL)
		}
		_ = child.Wait() // an error only if the test already waited or the child was killed
		for _, target := range targets {
			assert.Eventually(t, func() bool { return syscall.Kill(target, 0) != nil },
				10*time.Second, 10*time.Millisecond, "process %d still runs", target)
		}
	})
	return child
}

func assertNoPart(t *testing.T, text string, secrets ...string) {
	t.Helper()
	const partSize = 4
	for _, secret := range secrets {
		for i := 0; i+partSize <= len(secret); i++ {
			if part := secret[i : i+partSize]; strings.Contains(text, part) {
				t.Errorf("the output shows the part %q of %q:\n%s", part, secret, text)
				break
			}
		}
	}
}

func TestEnvFileWithSyntaxError_ShowsNoContent(t *testing.T) {
	const envFile = brokenLineMarker + "-broken\nMANAGEMENT_TOKEN=" + managementTokenMarker + "\nOPENAI_API_KEY=" + providerKeyMarker + "\n"
	webDir, err := filepath.Abs(filepath.Join("..", "..", "web"))
	require.NoError(t, err)

	tests := []struct {
		name       string
		args       []string
		wantOutput string // shows that the command continues after the warning
		wantInLog  string
	}{
		{name: "server", args: []string{"server"}, wantOutput: "Server started"},
		{name: "server -d", args: []string{"server", "-d", "--log-file", "server.log"},
			wantOutput: "Server started in daemon mode", wantInLog: "Server started"},
		{name: "admin", args: []string{"admin", "--listen", "127.0.0.1:0"}, wantOutput: "Admin UI server starting on 127.0.0.1:0"},
		{name: "migrate encrypt", args: []string{"migrate", "encrypt"}, wantOutput: "Encryption migration completed successfully"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dbPath, _ := newSQLiteFixture(t, nil, nil)
			key, _ := newTestKey(t)
			child := newCLIChild(t, []string{
				"LISTEN_ADDR=127.0.0.1:0",
				"MANAGEMENT_TOKEN=invented-environment-token",
				"LLM_PROXY_EVENT_BUS=in-memory",
				"DB_DRIVER=sqlite",
				"DATABASE_PATH=" + dbPath,
				"ENCRYPTION_KEY=" + key,
			}, tt.args...)
			require.NoError(t, os.Symlink(webDir, filepath.Join(child.Dir, "web"))) // the templates of the admin UI
			require.NoError(t, os.WriteFile(filepath.Join(child.Dir, ".env"), []byte(envFile), 0600))
			outPath := filepath.Join(t.TempDir(), "output")
			outFile, err := os.Create(outPath)
			require.NoError(t, err)
			defer func() { _ = outFile.Close() }()
			child.Stdout, child.Stderr = outFile, outFile

			require.NoError(t, child.Start())

			read := func(path string) string {
				content, _ := os.ReadFile(path) // the daemon creates its log file later
				return string(content)
			}
			logPath := filepath.Join(child.Dir, "server.log")
			assert.Eventually(t, func() bool {
				return strings.Contains(read(outPath), tt.wantOutput) && strings.Contains(read(logPath), tt.wantInLog)
			}, 30*time.Second, 20*time.Millisecond, "the command did not continue")
			out := read(outPath)
			assert.Contains(t, out, "Warning: Error loading .env file", "log:\n%s", read(logPath))
			assertNoPart(t, out+read(logPath), brokenLineMarker, managementTokenMarker, providerKeyMarker)
		})
	}
}

func TestAdmin_WarnsAboutMissingEnvFile(t *testing.T) {
	// Without a management token, the command exits after the warning.
	out, err := newCLIChild(t, nil, "admin", "--env", "missing.env").CombinedOutput()
	require.Error(t, err)
	assert.Contains(t, string(out), "Warning: Could not load env file missing.env")
	assert.Contains(t, string(out), "Management token is required")

	out, err = newCLIChild(t, nil, "admin").CombinedOutput()
	require.Error(t, err)
	assert.NotContains(t, string(out), "Warning")
}

func TestSecretFlags_HelpShowsNoDefault(t *testing.T) {
	secretFlags := []struct {
		cmd       *cobra.Command
		args      []string
		flag, env string
	}{
		{adminCmd, []string{"admin"}, "management-token", "MANAGEMENT_TOKEN"},
		{setupCmd, []string{"setup"}, "management-token", "MANAGEMENT_TOKEN"},
		{setupCmd, []string{"setup"}, "openai-key", "OPENAI_API_KEY"},
		{dispatcherCmd, []string{"dispatcher"}, "api-key", "LLM_PROXY_API_KEY"},
		{chatCmd, []string{"openai", "chat"}, "token", "PROXY_TOKEN"},
	}

	const valuesMarker = "LLM_PROXY_TEST_FLAG_VALUES"
	const valuesChecked = "all flags have the value of the environment"
	if os.Getenv(valuesMarker) == "1" {
		for _, f := range secretFlags {
			value := f.cmd.Flags().Lookup(f.flag).Value.String()
			require.NotEmpty(t, value)
			require.Equal(t, os.Getenv(f.env), value, "%v --%s", f.args, f.flag)
		}
		fmt.Println(valuesChecked)
		return
	}

	secrets := []string{managementTokenMarker, providerKeyMarker, dispatcherKeyMarker, proxyTokenMarker}
	env := []string{
		"MANAGEMENT_TOKEN=" + managementTokenMarker,
		"OPENAI_API_KEY=" + providerKeyMarker,
		"LLM_PROXY_API_KEY=" + dispatcherKeyMarker,
		"PROXY_TOKEN=" + proxyTokenMarker,
	}
	for _, f := range secretFlags {
		for arg, wantExit := range map[string]int{"--help": 0, "--unknown-flag": 1} {
			t.Run(strings.Join(append(f.args, f.flag, arg), " "), func(t *testing.T) {
				child := newCLIChild(t, env, append(f.args, arg)...)
				out, _ := child.CombinedOutput() // the exit code follows
				assert.Equal(t, wantExit, child.ProcessState.ExitCode())
				assert.Contains(t, string(out), "--"+f.flag+" string")
				assertNoPart(t, string(out), secrets...)
			})
		}
	}

	t.Run("a flag that is not given keeps the value of the environment", func(t *testing.T) {
		child := newCLIChild(t, nil, "-test.run=^TestSecretFlags_HelpShowsNoDefault$")
		child.Env = append([]string{valuesMarker + "=1"}, env...) // runs the check above, not the CLI
		out, err := child.CombinedOutput()
		require.NoError(t, err, "output:\n%s", out)
		assert.Contains(t, string(out), valuesChecked)
	})
}

func TestRunSetup_OutputShowsNoSecret(t *testing.T) {
	// Answers after the path question: provider key, management token, database, address, no project.
	const typed = "\n" + providerKeyMarker + "\n" + managementTokenMarker + "\n\n\nn\n"
	const typedNoToken = "\n" + providerKeyMarker + "\n\n\n\nn\n"
	const oldContent = "MANAGEMENT_TOKEN=" + managementTokenMarker + "\nOPENAI_API_KEY=" + providerKeyMarker + "\n"

	tests := []struct {
		name        string
		interactive bool
		key, token  string // the values of the flags
		input       string
		existing    bool
	}{
		{name: "non-interactive, given token", key: providerKeyMarker, token: managementTokenMarker},
		{name: "non-interactive, token with the prefix of a proxy token", key: "sk-" + providerKeyMarker, token: "sk-" + managementTokenMarker},
		{name: "non-interactive, generated token", key: providerKeyMarker},
		{name: "non-interactive, existing file", key: providerKeyMarker, token: managementTokenMarker, existing: true},
		{name: "interactive, typed token", interactive: true, input: typed},
		{name: "interactive, generated token", interactive: true, input: typedNoToken},
		{name: "interactive, values from flags", interactive: true, key: providerKeyMarker, token: managementTokenMarker, input: "\n\n\nn\n"},
		{name: "interactive, existing file", interactive: true, input: typed, existing: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, exitCodes := isolateSetup(t)
			interactiveSetup, openAIAPIKey, managementToken = tt.interactive, tt.key, tt.token
			if tt.existing {
				require.NoError(t, os.WriteFile(configPath, []byte(oldContent), 0600))
			}

			out := runSetupWithInput(t, tt.input)

			assertNoPart(t, out, providerKeyMarker, managementTokenMarker)
			if tt.existing {
				assert.Equal(t, []int{1}, *exitCodes)
				return
			}
			assert.Empty(t, *exitCodes)
			assert.Contains(t, out, "The file contains the management token")
			content, err := os.ReadFile(configPath)
			require.NoError(t, err)
			require.GreaterOrEqual(t, len(managementToken), 16)
			assert.Contains(t, string(content), "MANAGEMENT_TOKEN="+managementToken+"\n")
			assert.NotContains(t, out, managementToken[:8])
			assert.NotContains(t, out, managementToken[len(managementToken)-8:])
		})
	}
}
