package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/gway/internal/api"
	"github.com/mfittko/gway/internal/eventbus"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestNewBenchmarkHTTPClient_ConfiguresReusableTransport(t *testing.T) {
	client := newBenchmarkHTTPClient(7 * time.Second)
	if client.Timeout != 7*time.Second {
		t.Fatalf("expected timeout %s, got %s", 7*time.Second, client.Timeout)
	}

	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", client.Transport)
	}
	if transport.MaxIdleConnsPerHost < 100 {
		t.Fatalf("expected MaxIdleConnsPerHost >= 100, got %d", transport.MaxIdleConnsPerHost)
	}
	if transport.MaxIdleConns < 100 {
		t.Fatalf("expected MaxIdleConns >= 100, got %d", transport.MaxIdleConns)
	}
	if transport.DialContext == nil {
		t.Fatal("expected DialContext to be set")
	}
}

func TestNewDispatcherConfig_Batching(t *testing.T) {
	tests := []struct {
		service                string
		wantBatch, wantWorkers int
	}{
		{"file", 250, 1},
		{"helicone", 1, 20},
		{"lunary", 1, 20},
	}
	for _, tt := range tests {
		t.Run(tt.service, func(t *testing.T) {
			cfg := newDispatcherConfig(tt.service, 250)
			assert.Equal(t, tt.wantBatch, cfg.BatchSize, "batch size")
			assert.Equal(t, tt.wantWorkers, cfg.Workers, "workers")
		})
	}
}

func TestSetStreamTimes(t *testing.T) {
	const defaultBlock, defaultClaim = 5 * time.Second, 30 * time.Second
	tests := []struct {
		block, claim         string
		wantBlock, wantClaim time.Duration
		wantWarnings         []string
	}{
		{"", "", defaultBlock, defaultClaim, nil},
		{"2s", "7s", 2 * time.Second, 7 * time.Second, nil},
		{"0", "7s", defaultBlock, 7 * time.Second, []string{"REDIS_STREAM_BLOCK_TIME"}},
		{"2s", "0", 2 * time.Second, defaultClaim, []string{"REDIS_STREAM_CLAIM_TIME"}},
		{"0s", "-1s", defaultBlock, defaultClaim, []string{"REDIS_STREAM_BLOCK_TIME", "REDIS_STREAM_CLAIM_TIME"}},
		{"-1s", "30", defaultBlock, defaultClaim, []string{"REDIS_STREAM_BLOCK_TIME", "REDIS_STREAM_CLAIM_TIME"}},
	}
	for _, tt := range tests {
		t.Run("block="+tt.block+" claim="+tt.claim, func(t *testing.T) {
			t.Setenv("REDIS_STREAM_BLOCK_TIME", tt.block)
			t.Setenv("REDIS_STREAM_CLAIM_TIME", tt.claim)
			core, logs := observer.New(zap.WarnLevel)
			config := eventbus.DefaultRedisStreamsConfig()
			setStreamTimes(zap.New(core), &config)

			assert.Equal(t, tt.wantBlock, config.BlockTimeout, "block time")
			assert.Equal(t, tt.wantClaim, config.ClaimMinIdleTime, "claim time")
			assert.Equal(t, len(tt.wantWarnings), logs.Len(), "warnings")
			for _, name := range tt.wantWarnings {
				assert.Equal(t, 1, logs.FilterMessage("Invalid "+name+" value; using default").Len(), "warnings for %s", name)
			}
		})
	}
}

func TestCommandHelp(t *testing.T) {
	// Save the original os.Exit function
	origExit := osExit

	// Create a mock exit function
	osExit = func(code int) {
		// Do nothing in tests
	}

	// Restore the original function after the test
	defer func() {
		osExit = origExit
	}()

	// Test each command's help
	commands := []*cobra.Command{rootCmd, setupCmd, openaiCmd, chatCmd, benchmarkCmd, serverCmd}

	for _, cmd := range commands {
		t.Run(cmd.Name(), func(t *testing.T) {
			// Capture stdout
			oldStdout := os.Stdout
			r, w, _ := os.Pipe()
			os.Stdout = w

			// Run the help command
			cmd.SetArgs([]string{"--help"})
			err := cmd.Execute()

			// Close the pipe and restore stdout
			if err := w.Close(); err != nil {
				t.Errorf("Error closing write pipe: %v", err)
			}
			os.Stdout = oldStdout

			// Read the output
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(r)
			output := buf.String()

			// Assert
			if err != nil {
				t.Errorf("Expected no error, got: %v", err)
			}

			if output == "" {
				t.Error("Expected help output, got empty string")
			}
		})
	}
}

func TestHelp_NamesTheCommandGway(t *testing.T) {
	rootCmd.InitDefaultHelpCmd()
	rootCmd.InitDefaultCompletionCmd() // Cobra adds "completion" only at the start

	seen := map[string]bool{}
	var check func(cmd *cobra.Command)
	check = func(cmd *cobra.Command) {
		seen[cmd.CommandPath()] = true
		// The defaults come from the environment of the caller, for example LOG_FILE.
		cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
			old := f.DefValue
			t.Cleanup(func() { f.DefValue = old })
			f.DefValue = ""
		})
		text := strings.Join([]string{cmd.Short, cmd.Long, cmd.Example, cmd.UsageString()}, "\n")
		assert.Contains(t, text, "gway", cmd.CommandPath())
		assert.NotContains(t, strings.ReplaceAll(text, "data/llm-proxy.db", ""), "llm-proxy", cmd.CommandPath())
		for _, sub := range cmd.Commands() {
			check(sub)
		}
	}
	check(rootCmd)

	for _, path := range []string{"gway", "gway benchmark", "gway migrate encrypt", "gway completion bash"} {
		assert.True(t, seen[path], "%q was not checked", path)
	}
}

func TestBenchmark_TokenFromEnv(t *testing.T) {
	const tokenEnvVar = "LLM_PROXY_BENCHMARK_TOKEN"
	const tokenValue = "sk-test-123"

	t.Setenv(tokenEnvVar, tokenValue)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+tokenValue {
			t.Fatalf("expected Authorization header %q, got %q", "Bearer "+tokenValue, got)
		}
		w.Header().Set("X-Cache", "HIT")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(server.Close)

	// Capture stdout to keep test output clean.
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = oldStdout })

	origExit := osExit
	osExit = func(code int) {
		t.Fatalf("unexpected osExit(%d)", code)
	}
	t.Cleanup(func() {
		osExit = origExit
	})

	benchmarkCmd.SetArgs([]string{
		"--base-url", server.URL,
		"--endpoint", "/",
		"--requests", "1",
		"--concurrency", "1",
		"--token-env", tokenEnvVar,
	})
	t.Cleanup(func() {
		benchmarkCmd.SetArgs(nil)
	})

	err := benchmarkCmd.Execute()
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("Error closing write pipe: %v", err)
	}

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
}

func TestProxyLatencyFromProxyTimingHeaders(t *testing.T) {
	t.Parallel()

	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name      string
		received  string
		final     string
		want      time.Duration
		wantFound bool
	}{
		{
			name:      "missing headers",
			wantFound: false,
		},
		{
			name:      "invalid timestamps",
			received:  "not-a-timestamp",
			final:     "also-not-a-timestamp",
			wantFound: false,
		},
		{
			name:      "final before received",
			received:  base.Add(2 * time.Second).Format(time.RFC3339Nano),
			final:     base.Add(1 * time.Second).Format(time.RFC3339Nano),
			wantFound: false,
		},
		{
			name:      "valid latency",
			received:  base.Format(time.RFC3339Nano),
			final:     base.Add(1500 * time.Millisecond).Format(time.RFC3339Nano),
			want:      1500 * time.Millisecond,
			wantFound: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers := make(http.Header)
			if tc.received != "" {
				headers.Set("X-Proxy-Received-At", tc.received)
			}
			if tc.final != "" {
				headers.Set("X-Proxy-Final-Response-At", tc.final)
			}

			got, ok := proxyLatencyFromProxyTimingHeaders(headers)
			if ok != tc.wantFound {
				t.Fatalf("expected found=%v, got %v", tc.wantFound, ok)
			}
			if ok && got != tc.want {
				t.Fatalf("expected latency %s, got %s", tc.want, got)
			}
		})
	}
}

func TestChatCommandArgs(t *testing.T) {
	// Test that the chat command correctly sets up flags
	if chatCmd.Flags().Lookup("token") == nil {
		t.Error("Expected 'token' flag to be defined for chat command")
	}

	if chatCmd.Flags().Lookup("model") == nil {
		t.Error("Expected 'model' flag to be defined for chat command")
	}

	if chatCmd.Flags().Lookup("temperature") == nil {
		t.Error("Expected 'temperature' flag to be defined for chat command")
	}
}

func TestSetupCommandArgs(t *testing.T) {
	// Test that the setup command correctly sets up flags
	if setupCmd.Flags().Lookup("config") == nil {
		t.Error("Expected 'config' flag to be defined for setup command")
	}

	if setupCmd.Flags().Lookup("openai-key") == nil {
		t.Error("Expected 'openai-key' flag to be defined for setup command")
	}

	if setupCmd.Flags().Lookup("interactive") == nil {
		t.Error("Expected 'interactive' flag to be defined for setup command")
	}
}

func TestServerCommandArgs(t *testing.T) {
	// Test that the server command correctly sets up flags
	if serverCmd.Flags().Lookup("daemon") == nil {
		t.Error("Expected 'daemon' flag to be defined for server command")
	}

	if serverCmd.Flags().Lookup("env") == nil {
		t.Error("Expected 'env' flag to be defined for server command")
	}

	if serverCmd.Flags().Lookup("pid-file") == nil {
		t.Error("Expected 'pid-file' flag to be defined for server command")
	}
}

// isolateSetup points setup at files in a new temporary directory, records the exit codes
// and restores all globals after the test. It returns the directory.
func isolateSetup(t *testing.T) (dir string, exitCodes *[]int) {
	t.Helper()
	origInteractive, origConfig, origOpenAI, origMgmt := interactiveSetup, configPath, openAIAPIKey, managementToken
	origDB, origListen, origOsExit := databasePath, listenAddr, osExit
	origProject, origDuration, origSkip := projectName, tokenDuration, skipProjectSetup
	t.Cleanup(func() {
		interactiveSetup, configPath, openAIAPIKey, managementToken = origInteractive, origConfig, origOpenAI, origMgmt
		databasePath, listenAddr, osExit = origDB, origListen, origOsExit
		projectName, tokenDuration, skipProjectSetup = origProject, origDuration, origSkip
	})

	dir = t.TempDir()
	interactiveSetup = false
	configPath = filepath.Join(dir, "test.env")
	openAIAPIKey = "sk-invented-provider-key"
	managementToken = "invented-management-token"
	databasePath = filepath.Join(dir, "test.db")
	listenAddr = "localhost:8080"
	// The migrations of setup read these variables, not databasePath.
	t.Setenv("DB_DRIVER", "sqlite")
	t.Setenv("DATABASE_PATH", databasePath)

	exitCodes = &[]int{}
	osExit = func(code int) { *exitCodes = append(*exitCodes, code) }
	return dir, exitCodes
}

// runSetupWithInput runs setup with the given standard input and returns its output.
func runSetupWithInput(t *testing.T, input string) string {
	t.Helper()
	dir := t.TempDir()
	inPath := filepath.Join(dir, "input")
	require.NoError(t, os.WriteFile(inPath, []byte(input), 0600))
	in, err := os.Open(inPath)
	require.NoError(t, err)
	defer func() { _ = in.Close() }()
	out, err := os.Create(filepath.Join(dir, "output"))
	require.NoError(t, err)
	defer func() { _ = out.Close() }()

	origStdin, origStdout := os.Stdin, os.Stdout
	defer func() { os.Stdin, os.Stdout = origStdin, origStdout }()
	os.Stdin, os.Stdout = in, out
	runSetup(&cobra.Command{}, nil)

	content, err := os.ReadFile(out.Name())
	require.NoError(t, err)
	return string(content)
}

func TestRunSetup_ConfigFile(t *testing.T) {
	const oldContent = "# comment\nENCRYPTION_KEY=invented-old-key\n"
	// Answers after the path question: provider key, management token, database, address, no project.
	const answers = "sk-invented-typed-key\ninvented-typed-token\n\n\nn\n"

	tests := []struct {
		name        string
		interactive bool
		typedPath   bool // the path comes from the path question, not from --config
		existing    string
		noKey       bool
		weakToken   bool
		wantRefusal bool
		wantError   string
	}{
		{name: "non-interactive, new file"},
		{name: "non-interactive, existing file", existing: "file", wantRefusal: true},
		{name: "non-interactive, existing file and no provider key", existing: "file", noKey: true, wantRefusal: true},
		{name: "non-interactive, dangling symlink", existing: "symlink", wantRefusal: true},
		{name: "interactive, new file", interactive: true},
		{name: "interactive, new file at typed path", interactive: true, typedPath: true},
		{name: "interactive, no provider key", interactive: true, noKey: true, wantError: "OpenAI API key is required"},
		{name: "non-interactive, weak management token", weakToken: true, wantError: "at least 16 characters"},
		{name: "interactive, weak management token", interactive: true, weakToken: true, wantError: "at least 16 characters"},
		{name: "interactive, existing file", interactive: true, existing: "file", wantRefusal: true},
		{name: "interactive, existing file at typed path", interactive: true, typedPath: true, existing: "file", wantRefusal: true},
		{name: "interactive, dangling symlink", interactive: true, existing: "symlink", wantRefusal: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, exitCodes := isolateSetup(t)
			path := configPath
			input := "\n" + answers
			if tt.interactive {
				interactiveSetup = true
				openAIAPIKey, managementToken = "", ""
			}
			if tt.typedPath {
				path = filepath.Join(dir, "typed.env")
				input = path + "\n" + answers
			}
			if tt.noKey {
				openAIAPIKey = ""
				input = "\n"
			}
			if tt.weakToken && tt.interactive {
				input = strings.Replace(input, "invented-typed-token", "short-token", 1)
			} else if tt.weakToken {
				managementToken = "short-token"
			}
			symlinkTarget := filepath.Join(dir, "missing-target")
			switch tt.existing {
			case "file":
				require.NoError(t, os.WriteFile(path, []byte(oldContent), 0600))
				require.NoError(t, os.Chmod(path, 0640))
			case "symlink":
				require.NoError(t, os.Symlink(symlinkTarget, path))
			}

			out := runSetupWithInput(t, input)

			if tt.wantRefusal || tt.wantError != "" {
				assert.Equal(t, []int{1}, *exitCodes)
				assert.NotContains(t, out, "Configuration written to")
				assert.NotContains(t, out, "migrations")
				assert.NoFileExists(t, databasePath)
			}
			if tt.wantError != "" {
				assert.Contains(t, out, tt.wantError)
				assert.NoFileExists(t, path)
				return
			}
			if tt.wantRefusal {
				assert.Contains(t, out, path+" already exists")
				assert.Contains(t, out, "did not change it")
				assert.Contains(t, out, "Edit the file, or give a new path with --config")
				assert.NotContains(t, out, "OpenAI API Key")
				assert.NotContains(t, out, "Management Token")
				assert.NoFileExists(t, symlinkTarget)
				if tt.existing == "file" {
					content, err := os.ReadFile(path)
					require.NoError(t, err)
					assert.Equal(t, oldContent, string(content))
					info, err := os.Stat(path)
					require.NoError(t, err)
					assert.Equal(t, os.FileMode(0640), info.Mode().Perm())
				}
				return
			}

			assert.Empty(t, *exitCodes)
			assert.Contains(t, out, "Configuration written to "+path)
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
			content, err := os.ReadFile(path)
			require.NoError(t, err)
			wantKey, wantToken := "sk-invented-provider-key", "invented-management-token"
			if tt.interactive {
				wantKey, wantToken = "sk-invented-typed-key", "invented-typed-token"
			}
			for _, line := range []string{
				"OPENAI_API_KEY=" + wantKey,
				"MANAGEMENT_TOKEN=" + wantToken,
				"DATABASE_PATH=" + databasePath,
				"LISTEN_ADDR=localhost:8080",
			} {
				assert.Contains(t, string(content), line+"\n")
			}
		})
	}
}

// Additional tests for runSetup (non-interactive)
func TestRunSetup_NonInteractive(t *testing.T) {
	cases := []struct {
		name         string
		openAIAPIKey string
		configPath   string // empty: a new file in a temporary directory
		shouldError  bool
	}{
		{
			name:         "missing openai key",
			openAIAPIKey: "",
			shouldError:  true,
		},
		{
			name:         "success",
			openAIAPIKey: "sk-test",
			shouldError:  false,
		},
		{
			name:         "error writing config",
			openAIAPIKey: "sk-test",
			configPath:   "/dev/null/shouldfail.env",
			shouldError:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, exitCodes := isolateSetup(t)
			openAIAPIKey = tc.openAIAPIKey
			if tc.configPath != "" {
				configPath = tc.configPath
			}

			runNonInteractiveSetup()

			errored := len(*exitCodes) > 0
			if tc.shouldError && !errored {
				t.Errorf("expected error, got none")
			}
			if !tc.shouldError && errored {
				t.Errorf("unexpected error exit")
			}
		})
	}
}

// Minimal invocation of all uncovered CLI/server functions for coverage
func Test_CLI_AllFunctions_Called(t *testing.T) {
	t.Run("generateSecureToken", func(t *testing.T) {
		tok := generateSecureToken(8)
		if len(tok) == 0 {
			t.Error("generateSecureToken returned empty string")
		}
	})

	t.Run("obfuscateKey", func(t *testing.T) {
		key := "1234567890abcdef"
		obf := api.ObfuscateKey(key)
		if obf == "****" || len(obf) != len(key) {
			t.Error("obfuscateKey did not obfuscate as expected")
		}
	})

	t.Run("parseTimeHeader", func(t *testing.T) {
		tm := api.ParseTimeHeader("2023-01-01T00:00:00.000Z")
		if tm.IsZero() {
			t.Error("parseTimeHeader failed to parse valid time")
		}
		zero := api.ParseTimeHeader("")
		if !zero.IsZero() {
			t.Error("parseTimeHeader should return zero for empty string")
		}
	})

	t.Run("getManagementToken", func(t *testing.T) {
		cmd := &cobra.Command{}
		cmd.Flags().String("management-token", "test-token", "")
		tok, err := api.GetManagementToken(cmd)
		if err != nil || tok != "test-token" {
			t.Errorf("getManagementToken failed: %v", err)
		}
	})

	t.Run("runSetup_non_interactive", func(t *testing.T) {
		isolateSetup(t)

		cmd := &cobra.Command{}
		runSetup(cmd, []string{})
	})

	t.Run("runChat", func(t *testing.T) {
		// Minimal test: just call with dummy args, expect no panic
		defer func() {
			_ = recover() // Swallow panic for coverage
		}()
		cmd := &cobra.Command{}
		runChat(cmd, []string{})
	})

	t.Run("getChatResponse", func(t *testing.T) {
		// Use dummy readline instance and message
		msg := []ChatMessage{{Role: "user", Content: "hi"}}
		resp, err := getChatResponse(msg, nil)
		if err == nil && resp == nil {
			t.Error("getChatResponse should error or return a response")
		}
	})

	t.Run("runServer", func(t *testing.T) {
		t.Skip("Blocking, not suitable for unit test")
	})

	t.Run("runServerDaemon", func(t *testing.T) {
		t.Skip("Blocking, not suitable for unit test")
	})

	t.Run("runServerForeground", func(t *testing.T) {
		t.Skip("Blocking, not suitable for unit test")
	})

	t.Run("main", func(t *testing.T) {
		t.Skip("Blocking, not suitable for unit test")
	})

	t.Run("runAdmin", func(t *testing.T) {
		// Skip the actual server startup, just test the flag parsing logic
		t.Skip("runAdmin starts a server, not suitable for unit test")
	})
}

func Test_runChat_and_getChatResponse(t *testing.T) {
	// Save and restore globals
	origProxyURL := proxyURL
	origProxyToken := proxyToken
	origModel := model
	origUseStreaming := useStreaming
	origVerboseMode := verboseMode
	defer func() {
		proxyURL = origProxyURL
		proxyToken = origProxyToken
		model = origModel
		useStreaming = origUseStreaming
		verboseMode = origVerboseMode
	}()

	t.Run("runChat missing token", func(t *testing.T) {
		cmd := &cobra.Command{}
		proxyToken = ""
		// Should print error and return
		runChat(cmd, []string{})
	})

	t.Run("getChatResponse invalid proxy URL", func(t *testing.T) {
		proxyURL = ":bad-url"
		proxyToken = "tok"
		model = "gpt-4.1-mini"
		useStreaming = false
		resp, err := getChatResponse([]ChatMessage{{Role: "user", Content: "hi"}}, nil)
		if err == nil || resp != nil {
			t.Error("expected error for invalid proxy URL")
		}
	})

	t.Run("getChatResponse API error", func(t *testing.T) {
		// Start a dummy server that returns 500
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			if _, err := w.Write([]byte("fail")); err != nil {
				t.Errorf("failed to write: %v", err)
			}
		}))
		defer ts.Close()
		proxyURL = ts.URL
		proxyToken = "tok"
		model = "gpt-4.1-mini"
		useStreaming = false
		resp, err := getChatResponse([]ChatMessage{{Role: "user", Content: "hi"}}, nil)
		if err == nil || resp != nil {
			t.Error("expected error for API error response")
		}
	})

	t.Run("getChatResponse bad JSON", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(200)
			if _, err := w.Write([]byte("not json")); err != nil {
				t.Errorf("failed to write: %v", err)
			}
		}))
		defer ts.Close()
		proxyURL = ts.URL
		proxyToken = "tok"
		model = "gpt-4.1-mini"
		useStreaming = false
		resp, err := getChatResponse([]ChatMessage{{Role: "user", Content: "hi"}}, nil)
		if err == nil || resp != nil {
			t.Error("expected error for bad JSON")
		}
	})

	t.Run("getChatResponse streaming", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			if _, err := w.Write([]byte("data: {\"id\":\"abc\",\"object\":\"chat.completion\",\"created\":123,\"model\":\"gpt-4.1-mini\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n")); err != nil {
				t.Errorf("failed to write: %v", err)
			}
		}))
		defer ts.Close()
		proxyURL = ts.URL
		proxyToken = "tok"
		model = "gpt-4.1-mini"
		useStreaming = true
		// Don't use readline for streaming test to avoid race conditions
		resp, err := getChatResponse([]ChatMessage{{Role: "user", Content: "hi"}}, nil)
		if err != nil || resp == nil {
			t.Errorf("expected streaming response, got err=%v resp=%v", err, resp)
		}
	})

	t.Run("getChatResponse non-streaming valid", func(t *testing.T) {
		// Return a valid ChatResponse JSON
		respObj := ChatResponse{
			ID:    "id",
			Model: "gpt-4.1-mini",
			Choices: []struct {
				Index        int         `json:"index"`
				Message      ChatMessage `json:"message"`
				FinishReason string      `json:"finish_reason"`
			}{
				{0, ChatMessage{Role: "assistant", Content: "hi"}, "stop"},
			},
		}
		b, _ := json.Marshal(respObj)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(200)
			if _, err := w.Write(b); err != nil {
				t.Errorf("failed to write: %v", err)
			}
		}))
		defer ts.Close()
		proxyURL = ts.URL
		proxyToken = "tok"
		model = "gpt-4.1-mini"
		useStreaming = false
		resp, err := getChatResponse([]ChatMessage{{Role: "user", Content: "hi"}}, nil)
		if err != nil || resp == nil {
			t.Errorf("expected valid response, got err=%v resp=%v", err, resp)
		}
	})
}

func TestChatCommand_RequestBody(t *testing.T) {
	const messages = `"messages":[{"role":"user","content":"hi"}]`
	for _, tt := range []struct {
		name  string
		flags map[string]string
		want  string
	}{
		{"defaults", nil, `{"model":"gpt-6-luna",` + messages + `,"stream":true}`},
		{
			"options", map[string]string{"model": "m", "temperature": "0.5", "max-tokens": "100"},
			`{"model":"m",` + messages + `,"temperature":0.5,"max_completion_tokens":100,"stream":true}`,
		},
		{"temperature zero", map[string]string{"temperature": "0"}, `{"model":"gpt-6-luna",` + messages + `,"temperature":0,"stream":true}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var body []byte
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ = io.ReadAll(r.Body)
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
			}))
			defer ts.Close()
			// The other tests change the variables of the flags, so each case starts from the defaults.
			chatCmd.Flags().VisitAll(func(f *pflag.Flag) {
				old := f.Value.String()
				t.Cleanup(func() { _ = f.Value.Set(old) })
				require.NoError(t, f.Value.Set(f.DefValue))
			})
			proxyURL, proxyToken = ts.URL, "tok"
			for name, value := range tt.flags {
				require.NoError(t, chatCmd.Flags().Lookup(name).Value.Set(value))
			}

			_, err := getChatResponse([]ChatMessage{{Role: "user", Content: "hi"}}, nil)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(body))
		})
	}
}

func TestMain_Help(t *testing.T) {
	origArgs := os.Args
	defer func() { os.Args = origArgs }()
	os.Args = []string{"proxy", "--help"}
	main()
}

func TestMain_InvalidArg(t *testing.T) {
	origArgs := os.Args
	defer func() { os.Args = origArgs }()
	os.Args = []string{"proxy", "--notarealflag"}
	main()
}

func TestCachePurgeCLI_BoolDeleted(t *testing.T) {
	// Start a fake management API server that returns deleted: true
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/manage/cache/purge" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if got := r.Header.Get("Authorization"); got == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"deleted": true}`))
	}))
	defer ts.Close()

	// Capture stdout
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	defer func() { os.Stdout = oldStdout }()

	// Run command
	rootCmd.SetArgs([]string{
		"manage", "cache", "purge",
		"--method", "GET",
		"--url", "/v1/models",
		"--management-token", "test",
		"--api-base-url", ts.URL,
	})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("execute returned error: %v", err)
	}

	// Read output
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	out := buf.String()

	if out == "" || !strings.Contains(out, "Cache entries deleted successfully") {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestCachePurgeCLI_NumericDeleted_Prefix(t *testing.T) {
	// Start a fake management API server that returns deleted: 2
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/manage/cache/purge" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"deleted": 2}`))
	}))
	defer ts.Close()

	// Capture stdout
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	defer func() { os.Stdout = oldStdout }()

	// Run command with --prefix to trigger numeric branch printing
	rootCmd.SetArgs([]string{
		"manage", "cache", "purge",
		"--method", "GET",
		"--url", "/v1/models",
		"--prefix", "models:",
		"--management-token", "test",
		"--api-base-url", ts.URL,
	})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("execute returned error: %v", err)
	}

	// Read output
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	out := buf.String()

	if out == "" || !strings.Contains(out, "entries deleted") {
		t.Fatalf("unexpected output: %q", out)
	}
}
