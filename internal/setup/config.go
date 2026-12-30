// Package setup provides configuration setup and management utilities.
package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sofatutor/llm-proxy/internal/config"
	"github.com/sofatutor/llm-proxy/internal/utils"
)

// SetupConfig holds configuration parameters for setup
type SetupConfig struct {
	ConfigPath      string
	OpenAIAPIKey    string
	ManagementToken string
	DatabasePath    string
	ListenAddr      string
}

// ValidateConfig validates the setup configuration
func (sc *SetupConfig) ValidateConfig() error {
	if sc.OpenAIAPIKey == "" {
		return fmt.Errorf("OpenAI API key is required")
	}
	if sc.ConfigPath == "" {
		return fmt.Errorf("config path is required")
	}
	if sc.DatabasePath == "" {
		return fmt.Errorf("database path is required")
	}
	if sc.ListenAddr == "" {
		return fmt.Errorf("listen address is required")
	}
	return config.ValidateManagementToken(sc.ManagementToken)
}

// GenerateManagementToken generates a management token if not provided
func (sc *SetupConfig) GenerateManagementToken() error {
	if sc.ManagementToken == "" {
		token, err := utils.GenerateSecureToken(16)
		if err != nil {
			return fmt.Errorf("failed to generate management token: %w", err)
		}
		sc.ManagementToken = token
	}
	return nil
}

// WriteConfigFile writes the configuration to a new file. It never changes an existing file.
func (sc *SetupConfig) WriteConfigFile() error {
	if err := sc.ValidateConfig(); err != nil {
		return err
	}

	// Ensure directory exists
	dir := filepath.Dir(sc.ConfigPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	// Ensure database directory exists
	dbDir := filepath.Dir(sc.DatabasePath)
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		return fmt.Errorf("failed to create database directory: %w", err)
	}

	content := fmt.Sprintf(`# LLM Proxy Configuration
OPENAI_API_KEY=%s
MANAGEMENT_TOKEN=%s
DATABASE_PATH=%s
LISTEN_ADDR=%s
LOG_LEVEL=info
`, sc.OpenAIAPIKey, sc.ManagementToken, sc.DatabasePath, sc.ListenAddr)

	// O_EXCL also refuses a file that another process created after CheckConfigPath.
	file, err := os.OpenFile(sc.ConfigPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, fs.ErrExist) {
		return configExistsError(sc.ConfigPath)
	}
	if err != nil {
		return fmt.Errorf("failed to create config file: %w", err)
	}
	_, writeErr := file.WriteString(content)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}

	return nil
}

// CheckConfigPath returns an error if the path exists, also as a dangling symlink.
// WriteConfigFile reports all other problems with the path.
func CheckConfigPath(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return configExistsError(path)
	}
	return nil
}

func configExistsError(path string) error {
	return fmt.Errorf("configuration file %s already exists. Setup did not change it. "+
		"Edit the file, or give a new path with --config", path)
}

// RunNonInteractiveSetup performs non-interactive setup with the given configuration
func RunNonInteractiveSetup(sc *SetupConfig) error {
	if err := CheckConfigPath(sc.ConfigPath); err != nil {
		return err
	}

	if err := sc.GenerateManagementToken(); err != nil {
		return fmt.Errorf("failed to generate management token: %w", err)
	}

	if err := sc.WriteConfigFile(); err != nil {
		return fmt.Errorf("failed to write configuration: %w", err)
	}

	return nil
}
