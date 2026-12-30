package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupConfig_ValidateConfig(t *testing.T) {
	tests := []struct {
		name    string
		config  SetupConfig
		wantErr bool
		errText string
	}{
		{
			name: "valid config",
			config: SetupConfig{
				ConfigPath:      "test.env",
				OpenAIAPIKey:    "sk-test",
				ManagementToken: "invented-token-value",
				DatabasePath:    "db.sqlite",
				ListenAddr:      ":8080",
			},
			wantErr: false,
		},
		{
			name: "missing OpenAI key",
			config: SetupConfig{
				ConfigPath:      "test.env",
				ManagementToken: "invented-token-value",
				DatabasePath:    "db.sqlite",
				ListenAddr:      ":8080",
			},
			wantErr: true,
			errText: "OpenAI API key is required",
		},
		{
			name: "missing config path",
			config: SetupConfig{
				OpenAIAPIKey:    "sk-test",
				ManagementToken: "invented-token-value",
				DatabasePath:    "db.sqlite",
				ListenAddr:      ":8080",
			},
			wantErr: true,
			errText: "config path is required",
		},
		{
			name: "missing database path",
			config: SetupConfig{
				ConfigPath:      "test.env",
				OpenAIAPIKey:    "sk-test",
				ManagementToken: "invented-token-value",
				ListenAddr:      ":8080",
			},
			wantErr: true,
			errText: "database path is required",
		},
		{
			name: "missing listen address",
			config: SetupConfig{
				ConfigPath:      "test.env",
				OpenAIAPIKey:    "sk-test",
				ManagementToken: "invented-token-value",
				DatabasePath:    "db.sqlite",
			},
			wantErr: true,
			errText: "listen address is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.ValidateConfig()

			if tt.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
					return
				}
				if !strings.Contains(err.Error(), tt.errText) {
					t.Errorf("error = %q, want to contain %q", err.Error(), tt.errText)
				}
				return
			}

			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

func TestSetupConfig_GenerateManagementToken(t *testing.T) {
	t.Run("generates token when empty", func(t *testing.T) {
		config := &SetupConfig{}
		err := config.GenerateManagementToken()
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if config.ManagementToken == "" {
			t.Error("management token should be generated")
		}
		if len(config.ManagementToken) != 32 { // 16 bytes = 32 hex chars
			t.Errorf("token length = %d, want 32", len(config.ManagementToken))
		}
	})

	t.Run("preserves existing token", func(t *testing.T) {
		config := &SetupConfig{ManagementToken: "existing-token"}
		err := config.GenerateManagementToken()
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if config.ManagementToken != "existing-token" {
			t.Errorf("token = %q, want %q", config.ManagementToken, "existing-token")
		}
	})
}

func TestSetupConfig_WriteConfigFile(t *testing.T) {
	tmpDir := t.TempDir()

	t.Run("writes valid config", func(t *testing.T) {
		configPath := filepath.Join(tmpDir, "test.env")
		dbPath := filepath.Join(tmpDir, "db", "test.db")

		config := &SetupConfig{
			ConfigPath:      configPath,
			OpenAIAPIKey:    "sk-test-key",
			ManagementToken: "invented-test-token",
			DatabasePath:    dbPath,
			ListenAddr:      ":8080",
		}

		err := config.WriteConfigFile()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Check that file exists
		if _, err := os.Stat(configPath); err != nil {
			t.Errorf("config file not created: %v", err)
		}

		// Check content
		content, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatalf("failed to read config file: %v", err)
		}

		contentStr := string(content)
		expectedLines := []string{
			"OPENAI_API_KEY=sk-test-key",
			"MANAGEMENT_TOKEN=invented-test-token",
			"DATABASE_PATH=" + dbPath,
			"LISTEN_ADDR=:8080",
			"LOG_LEVEL=info",
		}

		for _, line := range expectedLines {
			if !strings.Contains(contentStr, line) {
				t.Errorf("config file missing line: %s", line)
			}
		}
	})

	t.Run("refuses an existing file", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "existing.env")
		if err := os.WriteFile(configPath, []byte("ENCRYPTION_KEY=invented\n"), 0600); err != nil {
			t.Fatalf("failed to create test file: %v", err)
		}
		config := &SetupConfig{
			ConfigPath:      configPath,
			OpenAIAPIKey:    "sk-test-key",
			ManagementToken: "invented-token-value",
			DatabasePath:    filepath.Join(tmpDir, "test.db"),
			ListenAddr:      ":8080",
		}

		err := config.WriteConfigFile()
		if err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Errorf("error = %v, want a refusal", err)
		}
		content, err := os.ReadFile(configPath)
		if err != nil || string(content) != "ENCRYPTION_KEY=invented\n" {
			t.Errorf("file changed: content %q, error %v", content, err)
		}
	})

	t.Run("fails if the file cannot be created", func(t *testing.T) {
		config := &SetupConfig{
			ConfigPath:      filepath.Join(t.TempDir(), strings.Repeat("x", 300)), // longer than a file name can be
			OpenAIAPIKey:    "sk-test-key",
			ManagementToken: "invented-token-value",
			DatabasePath:    filepath.Join(tmpDir, "test.db"),
			ListenAddr:      ":8080",
		}

		err := config.WriteConfigFile()
		if err == nil || !strings.Contains(err.Error(), "failed to create config file") {
			t.Errorf("error = %v, want a create error", err)
		}
	})

	t.Run("validates before writing", func(t *testing.T) {
		config := &SetupConfig{
			ConfigPath: filepath.Join(tmpDir, "invalid.env"),
			// Missing required fields
		}

		err := config.WriteConfigFile()
		if err == nil {
			t.Error("expected validation error, got nil")
		}
	})

	t.Run("creates directories", func(t *testing.T) {
		configPath := filepath.Join(tmpDir, "subdir", "config", "test.env")
		dbPath := filepath.Join(tmpDir, "subdir", "data", "test.db")

		config := &SetupConfig{
			ConfigPath:      configPath,
			OpenAIAPIKey:    "sk-test",
			ManagementToken: "invented-token-value",
			DatabasePath:    dbPath,
			ListenAddr:      ":8080",
		}

		err := config.WriteConfigFile()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Check that directories were created
		if _, err := os.Stat(filepath.Dir(configPath)); err != nil {
			t.Error("config directory not created")
		}
		if _, err := os.Stat(filepath.Dir(dbPath)); err != nil {
			t.Error("database directory not created")
		}
	})

	t.Run("fails with invalid config directory", func(t *testing.T) {
		// Try to create config in a file (not directory)
		existingFile := filepath.Join(tmpDir, "existing-file")
		err := os.WriteFile(existingFile, []byte("content"), 0644)
		if err != nil {
			t.Fatalf("failed to create test file: %v", err)
		}

		config := &SetupConfig{
			ConfigPath:      filepath.Join(existingFile, "cannot-create.env"), // Invalid path
			OpenAIAPIKey:    "sk-test",
			ManagementToken: "invented-token-value",
			DatabasePath:    filepath.Join(tmpDir, "test.db"),
			ListenAddr:      ":8080",
		}

		err = config.WriteConfigFile()
		if err == nil {
			t.Error("expected error for invalid config directory, got nil")
		}
		if !strings.Contains(err.Error(), "failed to create config directory") {
			t.Errorf("expected config directory error, got: %v", err)
		}
	})

	t.Run("fails with invalid database directory", func(t *testing.T) {
		// Create a file where we want to create a directory
		existingFile := filepath.Join(tmpDir, "db-file")
		err := os.WriteFile(existingFile, []byte("content"), 0644)
		if err != nil {
			t.Fatalf("failed to create test file: %v", err)
		}

		config := &SetupConfig{
			ConfigPath:      filepath.Join(tmpDir, "test.env"),
			OpenAIAPIKey:    "sk-test",
			ManagementToken: "invented-token-value",
			DatabasePath:    filepath.Join(existingFile, "cannot-create.db"), // Invalid path
			ListenAddr:      ":8080",
		}

		err = config.WriteConfigFile()
		if err == nil {
			t.Error("expected error for invalid database directory, got nil")
		}
		if !strings.Contains(err.Error(), "failed to create database directory") {
			t.Errorf("expected database directory error, got: %v", err)
		}
	})
}

func TestSetup_RefusesWeakManagementToken(t *testing.T) {
	modes := map[string]func(*SetupConfig) error{
		"interactive":     (*SetupConfig).WriteConfigFile, // the call of interactive setup
		"non-interactive": RunNonInteractiveSetup,
	}
	reasons := map[string]string{ // by token
		"QWA1QWB2QWC3QWD":                  "at least 16 characters",
		"replace_with_secure_random_token": "example value of .env.example",
	}
	for mode, run := range modes {
		for token, reason := range reasons {
			t.Run(mode+", "+reason, func(t *testing.T) {
				dir := t.TempDir()
				err := run(&SetupConfig{
					ConfigPath:      filepath.Join(dir, "config", "test.env"),
					OpenAIAPIKey:    "sk-test-key",
					ManagementToken: token,
					DatabasePath:    filepath.Join(dir, "data", "test.db"),
					ListenAddr:      ":8080",
				})
				if err == nil {
					t.Fatal("expected an error, got nil")
				}
				for _, want := range []string{"MANAGEMENT_TOKEN", reason, "openssl rand -base64 32"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error = %q, want to contain %q", err, want)
					}
				}
				if strings.Contains(err.Error(), token[:4]) {
					t.Errorf("error contains a part of the token: %v", err)
				}
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
					t.Errorf("setup wrote %v, error %v", entries, err)
				}
			})
		}
	}
}

func TestRunNonInteractiveSetup(t *testing.T) {
	tmpDir := t.TempDir()

	t.Run("successful setup", func(t *testing.T) {
		config := &SetupConfig{
			ConfigPath:   filepath.Join(tmpDir, "success.env"),
			OpenAIAPIKey: "sk-test-key",
			DatabasePath: filepath.Join(tmpDir, "test.db"),
			ListenAddr:   ":8080",
			// ManagementToken left empty to test generation
		}

		err := RunNonInteractiveSetup(config)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Check that token was generated
		if config.ManagementToken == "" {
			t.Error("management token should be generated")
		}

		// Check that file was written
		if _, err := os.Stat(config.ConfigPath); err != nil {
			t.Error("config file not created")
		}
	})

	t.Run("validation failure", func(t *testing.T) {
		config := &SetupConfig{
			ConfigPath: filepath.Join(tmpDir, "invalid.env"),
			// Missing required fields
		}

		err := RunNonInteractiveSetup(config)
		if err == nil {
			t.Error("expected error, got nil")
		}
	})
}
