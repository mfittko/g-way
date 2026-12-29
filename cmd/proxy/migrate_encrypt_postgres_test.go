//go:build postgres && integration

package main

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/sofatutor/llm-proxy/internal/database"
	"github.com/sofatutor/llm-proxy/internal/encryption"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setMigrateEncryptPostgresEnv sets every variable that selects the database or the key.
func setMigrateEncryptPostgresEnv(t *testing.T, databaseURL string) *encryption.Encryptor {
	t.Helper()
	oldEnvFile := serverEnvFile
	serverEnvFile = filepath.Join(t.TempDir(), "missing.env")
	t.Cleanup(func() { serverEnvFile = oldEnvFile })

	key, err := encryption.GenerateKeyBase64()
	require.NoError(t, err)
	encryptor, err := encryption.NewEncryptorFromBase64Key(key)
	require.NoError(t, err)
	t.Setenv("DB_DRIVER", "postgres")
	t.Setenv("DATABASE_URL", databaseURL)
	t.Setenv("DATABASE_PATH", "")
	t.Setenv("ENCRYPTION_KEY", key)
	return encryptor
}

func TestMigrateEncryptPostgres(t *testing.T) {
	baseURL := os.Getenv("TEST_POSTGRES_URL")
	if baseURL == "" {
		t.Skip("TEST_POSTGRES_URL not set; skipping PostgreSQL integration test")
	}
	ctx := context.Background()

	// The command converts the whole database, so the test uses its own schema.
	const schema = "migrate_encrypt_test"
	config := database.DefaultFullConfig()
	config.Driver = database.DriverPostgres
	config.DatabaseURL = baseURL
	admin, err := database.NewFromConfig(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })
	_, err = admin.DB().ExecContext(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
	require.NoError(t, err)
	_, err = admin.DB().ExecContext(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.DB().ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE") })

	parsed, err := url.Parse(baseURL)
	require.NoError(t, err)
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	encryptor := setMigrateEncryptPostgresEnv(t, parsed.String())

	config.DatabaseURL = parsed.String()
	db, err := database.NewFromConfig(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.DB().ExecContext(ctx, "INSERT INTO projects (id, name, api_key) VALUES ('project-1', 'name-1', 'sk-invented')")
	require.NoError(t, err)
	_, err = db.DB().ExecContext(ctx, "INSERT INTO tokens (id, token, project_id) VALUES ('6f1c2f4e-0000-4000-8000-000000000001', 'sk-invented-token', 'project-1')")
	require.NoError(t, err)

	readRows := func() (apiKey, updatedAt, token string) {
		require.NoError(t, db.DB().QueryRowContext(ctx,
			"SELECT p.api_key, p.updated_at::text, t.token FROM projects p JOIN tokens t ON t.project_id = p.id").
			Scan(&apiKey, &updatedAt, &token))
		return apiKey, updatedAt, token
	}

	require.NoError(t, runMigrateEncrypt(migrateEncryptCmd, nil))
	apiKey, updatedAt, token := readRows()
	require.True(t, encryption.IsEncrypted(apiKey))
	plain, err := encryptor.Decrypt(apiKey)
	require.NoError(t, err)
	assert.Equal(t, "sk-invented", plain)
	assert.Equal(t, encryption.NewTokenHasher().CreateLookupKey("sk-invented-token"), token)

	require.NoError(t, runMigrateEncrypt(migrateEncryptCmd, nil))
	apiKey2, updatedAt2, token2 := readRows()
	assert.Equal(t, []string{apiKey, updatedAt, token}, []string{apiKey2, updatedAt2, token2})
}

func TestMigrateEncryptPostgres_InvalidURLIsNotShown(t *testing.T) {
	for name, invalidURL := range map[string]string{
		"invalid port":                "postgres://user:invented-url-secret@127.0.0.1:notaport/llmproxy",   // secret-scan:allow invented value of a test
		"unencoded @ in the password": "postgres://user:invented@invented-url-secret@127.0.0.1:1/llmproxy", // secret-scan:allow invented value of a test
	} {
		t.Run(name, func(t *testing.T) {
			setMigrateEncryptPostgresEnv(t, invalidURL)

			err := runMigrateEncrypt(migrateEncryptCmd, nil)

			require.EqualError(t, err, "failed to open postgres database: DATABASE_URL is not valid, or the database server is not reachable")
		})
	}
}
