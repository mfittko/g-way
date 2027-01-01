//go:build !postgres

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/gway/internal/encryption"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestCheckStoredSecrets(t *testing.T) {
	key, encryptor := newTestKey(t)
	otherKey, otherEncryptor := newTestKey(t)
	fits := func() string { return encryptValue(t, encryptor, "sk-fits") }
	fails := func() string { return encryptValue(t, otherEncryptor, "sk-fails") }
	hashedToken := encryption.NewTokenHasher().CreateLookupKey("sk-token")

	tests := []struct {
		name    string
		noKey   bool
		apiKeys []string
		tokens  []string
		wantErr []string
		wantLog bool
	}{
		{name: "no key, empty database", noKey: true},
		{name: "no key, plaintext data", noKey: true, apiKeys: []string{"sk-plaintext"}, tokens: []string{"sk-token"}},
		{name: "no key, empty api_key", noKey: true, apiKeys: []string{""}},
		{name: "no key, encrypted provider key", noKey: true, apiKeys: []string{fits(), "sk-plaintext"},
			wantErr: []string{"ENCRYPTION_KEY is not set", "1 encrypted provider keys", "0 hashed tokens"}},
		{name: "no key, hashed token", noKey: true, apiKeys: []string{"sk-plaintext"}, tokens: []string{hashedToken, "sk-token"},
			wantErr: []string{"ENCRYPTION_KEY is not set", "0 encrypted provider keys", "1 hashed tokens"}},
		{name: "key, empty database"},
		{name: "key, plaintext data", apiKeys: []string{"sk-plaintext"}, tokens: []string{"sk-token"}},
		{name: "key, empty api_key", apiKeys: []string{""}, tokens: []string{hashedToken}},
		{name: "key fits all", apiKeys: []string{fits(), "", fits()}, tokens: []string{hashedToken}},
		{name: "key fits none", apiKeys: []string{fails(), "sk-plaintext", "", fails()},
			wantErr: []string{"none of the 2 encrypted provider keys", "project-00, project-03"}},
		{name: "key fits some", apiKeys: []string{fits(), fails(), "sk-plaintext", fails()}, wantLog: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateMigrateEnv(t)
			_, db := newSQLiteFixture(t, tt.apiKeys, tt.tokens)
			checkEncryptor := encryptor
			if tt.noKey {
				checkEncryptor = nil
			}
			core, logs := observer.New(zapcore.DebugLevel)

			err := checkStoredSecrets(context.Background(), db, checkEncryptor, zap.New(core))

			output := ""
			if tt.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				output = err.Error()
				for _, want := range append(tt.wantErr, encryptionDocsPath) {
					assert.Contains(t, output, want)
				}
			}
			if tt.wantLog {
				require.Equal(t, 1, logs.Len())
				entry := logs.All()[0]
				assert.Equal(t, zapcore.ErrorLevel, entry.Level)
				fields := entry.ContextMap()
				assert.EqualValues(t, 2, fields["failed"])
				assert.EqualValues(t, 3, fields["total"])
				assert.Equal(t, []any{"project-01", "project-03"}, fields["project_ids"])
				assert.Contains(t, fields["hint"], encryptionDocsPath)
				output += entry.Message + fmt.Sprint(fields)
			} else {
				assert.Zero(t, logs.Len())
			}
			for _, secret := range []string{key, otherKey, "sk-", encryption.EncryptedPrefix, hashedToken} {
				assert.NotContains(t, output, secret)
			}
		})
	}
}

func TestCheckStoredSecrets_FailedReadStopsStart(t *testing.T) {
	_, encryptor := newTestKey(t)
	tests := []struct {
		name      string
		table     string
		encryptor *encryption.Encryptor
	}{
		{"projects with key", "projects", encryptor},
		{"projects without key", "projects", nil},
		{"tokens without key", "tokens", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateMigrateEnv(t)
			_, db := newSQLiteFixture(t, nil, nil)
			_, err := db.DB().Exec("ALTER TABLE " + tt.table + " RENAME TO renamed")
			require.NoError(t, err)

			err = checkStoredSecrets(context.Background(), db, tt.encryptor, zap.NewNop())

			require.ErrorContains(t, err, "no such table: "+tt.table)
		})
	}
}

// The recovery in docs/security/encryption.md empties api_key with SQL and then sets a new provider key.
func TestCheckStoredSecrets_Recovery(t *testing.T) {
	_, encryptor := newTestKey(t)
	_, otherEncryptor := newTestKey(t)
	fails := encryptValue(t, otherEncryptor, "sk-fails")
	for name, apiKeys := range map[string][]string{
		"all provider keys fail":  {fails},
		"some provider keys fail": {fails, encryptValue(t, encryptor, "sk-fits")},
	} {
		t.Run(name, func(t *testing.T) {
			isolateMigrateEnv(t)
			ctx := context.Background()
			_, db := newSQLiteFixture(t, apiKeys, nil)
			core, logs := observer.New(zapcore.DebugLevel)
			err := checkStoredSecrets(ctx, db, encryptor, zap.New(core))
			require.True(t, err != nil || logs.Len() == 1, "the check must report the failing project")
			logs.TakeAll()

			_, err = db.DB().Exec("UPDATE projects SET api_key = '' WHERE id = 'project-00'")
			require.NoError(t, err)
			require.NoError(t, checkStoredSecrets(ctx, db, encryptor, zap.New(core)))
			assert.Zero(t, logs.Len())

			store := encryption.NewSecureProjectStore(db, encryptor)
			project, err := store.GetProjectByID(ctx, "project-00")
			require.NoError(t, err)
			project.APIKey = "sk-new"
			require.NoError(t, store.UpdateProject(ctx, project))

			stored, err := db.GetAPIKeyForProject(ctx, "project-00")
			require.NoError(t, err)
			require.True(t, encryption.IsEncrypted(stored))
			plain, err := encryptor.Decrypt(stored)
			require.NoError(t, err)
			assert.Equal(t, "sk-new", plain)
			require.NoError(t, checkStoredSecrets(ctx, db, encryptor, zap.New(core)))
			assert.Zero(t, logs.Len())
		})
	}
}

func TestServerCommand_RefusesToStart(t *testing.T) {
	const childMarker = "LLM_PROXY_TEST_SERVER_CHILD"
	if os.Getenv(childMarker) == "1" {
		rootCmd.SetArgs([]string{"server"})
		_ = rootCmd.Execute()
		return
	}

	key, encryptor := newTestKey(t)
	wrongKey, _ := newTestKey(t)
	execPath, err := os.Executable() // absolute, because child.Dir changes the working directory
	require.NoError(t, err)
	for name, tt := range map[string]struct{ driver, key, wantText string }{
		"wrong key":     {"sqlite", wrongKey, "none of the 1 encrypted provider keys"},
		"missing key":   {"sqlite", "", "ENCRYPTION_KEY is not set, but the database holds"},
		"malformed key": {"sqlite", "invented-short-key", "Failed to initialize encryptor - check ENCRYPTION_KEY format"},
		"MySQL":         {"mysql", key, "move the data to PostgreSQL and set DB_DRIVER=postgres, see https://github.com/mfittko/gway/blob/main/docs/database/mysql-to-postgresql.md"},
		"unknown":       {"postgresql", key, "DB_DRIVER 'postgresql' is not supported; set it to sqlite or postgres"},
	} {
		t.Run(name, func(t *testing.T) {
			path, _ := newSQLiteFixture(t, []string{encryptValue(t, encryptor, "sk-invented")}, nil)

			// The timeout stops a server that starts by mistake.
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, execPath, "-test.run=^TestServerCommand_RefusesToStart$")
			child.Dir = t.TempDir() // holds no .env file
			child.Env = []string{
				childMarker + "=1",
				"LISTEN_ADDR=127.0.0.1:0",
				"MANAGEMENT_TOKEN=invented-management-token",
				"LLM_PROXY_EVENT_BUS=in-memory",
				"DB_DRIVER=" + tt.driver,
				"DATABASE_URL=",
				"DATABASE_PATH=" + path,
				"REQUIRE_ENCRYPTION_KEY=false",
				"ENCRYPTION_KEY=" + tt.key,
			}
			out, err := child.CombinedOutput()

			require.NoError(t, ctx.Err(), "the server did not exit:\n%s", out)
			var exitErr *exec.ExitError
			require.ErrorAs(t, err, &exitErr, "output:\n%s", out)
			assert.Equal(t, 1, exitErr.ExitCode())
			assert.Contains(t, string(out), tt.wantText)
			assert.NotContains(t, string(out), "Server starting")
			for _, secret := range []string{tt.key, "sk-invented", encryption.EncryptedPrefix} {
				if secret != "" {
					assert.False(t, strings.Contains(string(out), secret), "the output shows a key")
				}
			}
		})
	}
}
