//go:build !postgres

package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mfittko/gway/internal/database"
	"github.com/mfittko/gway/internal/encryption"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	stopServerNotice   = "The server must be stopped"
	startServerNotice  = "Start the server with this ENCRYPTION_KEY"
	replaceKeysNotice  = "Replace the provider keys that were stored in plaintext"
	stopAndRunAgain    = "Stop the server and run the command again"
	inventedURLSecret  = "invented-url-secret"
	inventedDriverURL  = "db://user:" + inventedURLSecret + "@127.0.0.1:1/llmproxy"
	encryptionDocsPath = "docs/security/encryption.md"
)

// isolateMigrateEnv removes the settings of the caller, so that no test reaches a real database.
func isolateMigrateEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"DB_DRIVER", "DATABASE_URL", "DATABASE_PATH", "ENCRYPTION_KEY"} {
		t.Setenv(name, "") // restores the old value after the test
		require.NoError(t, os.Unsetenv(name))
	}
	setServerEnvFile(t, filepath.Join(t.TempDir(), "missing.env"))
}

func setServerEnvFile(t *testing.T, path string) {
	t.Helper()
	old := serverEnvFile
	serverEnvFile = path
	t.Cleanup(func() { serverEnvFile = old })
}

func writeServerEnvFile(t *testing.T, content string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.env")
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
	setServerEnvFile(t, path)
}

// runMigrateCLI runs "gway migrate <args>" and returns everything that it prints or logs.
func runMigrateCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	outFile, err := os.Create(filepath.Join(t.TempDir(), "output"))
	require.NoError(t, err)
	defer func() { _ = outFile.Close() }()

	oldStdout, oldLog, oldPath := os.Stdout, log.Writer(), databasePath
	os.Stdout = outFile
	log.SetOutput(outFile)
	rootCmd.SetOut(outFile)
	rootCmd.SetErr(outFile)
	defer func() {
		os.Stdout = oldStdout
		log.SetOutput(oldLog)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		databasePath = oldPath
		migrateCmd.PersistentFlags().Lookup("db").Changed = false
	}()

	rootCmd.SetArgs(append([]string{"migrate"}, args...))
	runErr := rootCmd.Execute()
	out, err := os.ReadFile(outFile.Name())
	require.NoError(t, err)
	return string(out), runErr
}

func newTestKey(t *testing.T) (string, *encryption.Encryptor) {
	t.Helper()
	key, err := encryption.GenerateKeyBase64()
	require.NoError(t, err)
	encryptor, err := encryption.NewEncryptorFromBase64Key(key)
	require.NoError(t, err)
	return key, encryptor
}

func encryptValue(t *testing.T, encryptor *encryption.Encryptor, value string) string {
	t.Helper()
	encrypted, err := encryptor.Encrypt(value)
	require.NoError(t, err)
	return encrypted
}

// newSQLiteFixture creates a database file. The returned connection stays open during the test,
// so that SQLite does not remove the -wal file when the command closes its own connections.
func newSQLiteFixture(t *testing.T, apiKeys, tokens []string) (string, *database.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "llm-proxy.db")
	config := database.DefaultFullConfig()
	config.Path = path
	db, err := database.NewFromConfig(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	for i, apiKey := range apiKeys {
		_, err := db.DB().Exec("INSERT INTO projects (id, name, api_key) VALUES (?, ?, ?)",
			fmt.Sprintf("project-%02d", i), fmt.Sprintf("name-%02d", i), apiKey)
		require.NoError(t, err)
	}
	for i, token := range tokens {
		_, err := db.DB().Exec("INSERT INTO tokens (id, token, project_id) VALUES (?, ?, 'project-00')",
			fmt.Sprintf("token-%02d", i), token)
		require.NoError(t, err)
	}
	return path, db
}

// dumpRows returns the columns that the command can change.
func dumpRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT id, api_key, updated_at FROM projects
		UNION ALL SELECT id, token, created_at FROM tokens ORDER BY 1`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var dump []string
	for rows.Next() {
		var id, secret, changed string
		require.NoError(t, rows.Scan(&id, &secret, &changed))
		dump = append(dump, id+"|"+secret+"|"+changed)
	}
	require.NoError(t, rows.Err())
	return dump
}

func plaintextInFiles(t *testing.T, path string, secrets []string) []string {
	t.Helper()
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	wal, err := os.ReadFile(path + "-wal")
	require.NoError(t, err, "the open fixture connection must keep the -wal file")
	content = append(content, wal...)
	var found []string
	for _, secret := range secrets {
		if strings.Contains(string(content), secret) {
			found = append(found, secret)
		}
	}
	return found
}

func TestMigrateEncryptCommands_DatabaseSelection(t *testing.T) {
	sqliteFile := func(t *testing.T) string {
		path, _ := newSQLiteFixture(t, nil, nil)
		return path
	}
	missingFile := func(t *testing.T) string {
		return filepath.Join(t.TempDir(), "missing-dir", "missing.db")
	}
	// envFile and args may contain %s for the path of the case.
	tests := []struct {
		name    string
		path    func(t *testing.T) string
		env     map[string]string
		envFile string
		args    []string
		wantOut string
		wantErr string
	}{
		{name: "DATABASE_PATH", path: sqliteFile, env: map[string]string{"DATABASE_PATH": "%s"}, wantOut: "Database: sqlite (%s)"},
		{name: "DATABASE_PATH only in .env", path: sqliteFile, envFile: "DATABASE_PATH=%s\n", wantOut: "Database: sqlite (%s)"},
		{name: "environment wins over .env", path: sqliteFile, env: map[string]string{"DATABASE_PATH": "%s"}, envFile: "DATABASE_PATH=/nonexistent/other.db\n", wantOut: "Database: sqlite (%s)"},
		{name: "--db wins over DATABASE_PATH", path: sqliteFile, env: map[string]string{"DATABASE_PATH": "/nonexistent/other.db"}, args: []string{"--db", "%s"}, wantOut: "Database: sqlite (%s)"},
		{name: "missing DATABASE_PATH file", path: missingFile, env: map[string]string{"DATABASE_PATH": "%s"}, wantErr: "no such file"},
		{name: "missing --db file", path: missingFile, args: []string{"--db", "%s"}, wantErr: "no such file"},
		{name: "postgres", path: missingFile, env: map[string]string{"DB_DRIVER": "postgres", "DATABASE_URL": inventedDriverURL, "DATABASE_PATH": "%s"}, wantOut: "Database: postgres\n", wantErr: "PostgreSQL support not compiled in"},
		{name: "mysql", path: missingFile, env: map[string]string{"DB_DRIVER": "mysql", "DATABASE_URL": inventedDriverURL, "DATABASE_PATH": "%s"}, wantOut: "Database: mysql\n", wantErr: "v0.6.0 is the last version with MySQL support"},
		{name: "unknown driver", path: missingFile, env: map[string]string{"DB_DRIVER": "postgresql", "DATABASE_PATH": "%s"}, wantErr: "DB_DRIVER 'postgresql' is not supported"},
		{name: "postgres only in .env", path: missingFile, envFile: "DB_DRIVER=postgres\nDATABASE_URL=" + inventedDriverURL + "\nDATABASE_PATH=%s\n", wantOut: "Database: postgres\n", wantErr: "PostgreSQL support not compiled in"},
		{name: "mysql only in .env", path: missingFile, envFile: "DB_DRIVER=mysql\nDATABASE_URL=" + inventedDriverURL + "\nDATABASE_PATH=%s\n", wantOut: "Database: mysql\n", wantErr: "v0.6.0 is the last version with MySQL support"},
		{name: "--db with postgres", path: missingFile, env: map[string]string{"DB_DRIVER": "postgres", "DATABASE_URL": inventedDriverURL}, args: []string{"--db", "%s"}, wantErr: "--db selects a SQLite file, but DB_DRIVER is postgres"},
		{name: "--db with mysql", path: missingFile, env: map[string]string{"DB_DRIVER": "mysql", "DATABASE_URL": inventedDriverURL}, args: []string{"--db", "%s"}, wantErr: "--db selects a SQLite file, but DB_DRIVER is mysql"},
		{name: "unreadable .env gives a warning without its content", path: sqliteFile, env: map[string]string{"DATABASE_PATH": "%s"}, envFile: "bad line\nDATABASE_URL=" + inventedDriverURL + "\n", wantOut: "Warning: "},
	}

	for _, command := range []string{"encrypt", "encrypt-status"} {
		for _, tt := range tests {
			t.Run(command+"/"+tt.name, func(t *testing.T) {
				isolateMigrateEnv(t)
				key, _ := newTestKey(t)
				t.Setenv("ENCRYPTION_KEY", key)
				path := tt.path(t)
				insertPath := func(s string) string { return strings.ReplaceAll(s, "%s", path) }
				for name, value := range tt.env {
					t.Setenv(name, insertPath(value))
				}
				if tt.envFile != "" {
					writeServerEnvFile(t, insertPath(tt.envFile))
				}
				args := []string{command}
				for _, arg := range tt.args {
					args = append(args, insertPath(arg))
				}

				out, err := runMigrateCLI(t, args...)

				assert.Contains(t, out, insertPath(tt.wantOut))
				assert.NotContains(t, out, inventedURLSecret)
				if tt.wantErr == "" {
					require.NoError(t, err)
					return
				}
				require.ErrorContains(t, err, tt.wantErr)
				assert.NotContains(t, err.Error(), inventedURLSecret)
				assert.NoDirExists(t, filepath.Dir(path))
			})
		}
	}
}

func TestMigrateEncrypt_KeyOnlyInEnvFile(t *testing.T) {
	isolateMigrateEnv(t)
	key, encryptor := newTestKey(t)
	path, db := newSQLiteFixture(t, []string{"sk-invented"}, []string{"sk-token"})
	writeServerEnvFile(t, "ENCRYPTION_KEY="+key+"\nDATABASE_PATH="+path+"\n")

	_, err := runMigrateCLI(t, "encrypt")
	require.NoError(t, err)

	projects, err := db.ListProjects(context.Background())
	require.NoError(t, err)
	require.True(t, encryption.IsEncrypted(projects[0].APIKey))
	plain, err := encryptor.Decrypt(projects[0].APIKey)
	require.NoError(t, err)
	assert.Equal(t, "sk-invented", plain)
}

func TestMigrateEncrypt_RefusesMissingOrInvalidKey(t *testing.T) {
	for name, tt := range map[string]struct{ key, wantErr string }{
		"missing": {"", "ENCRYPTION_KEY environment variable is required"},
		"invalid": {"invented-short-key", "failed to create encryptor"},
	} {
		t.Run(name, func(t *testing.T) {
			isolateMigrateEnv(t)
			path, db := newSQLiteFixture(t, []string{"sk-invented"}, nil)
			t.Setenv("ENCRYPTION_KEY", tt.key)
			before := dumpRows(t, db.DB())

			out, err := runMigrateCLI(t, "encrypt", "--db", path)

			require.ErrorContains(t, err, tt.wantErr)
			assert.Equal(t, before, dumpRows(t, db.DB()))
			if tt.key != "" {
				assert.NotContains(t, out+err.Error(), tt.key)
			}
		})
	}
}

func TestMigrateEncrypt_ChangesNoRowWhenKeysDoNotDecrypt(t *testing.T) {
	isolateMigrateEnv(t)
	key, encryptor := newTestKey(t)
	otherKey, otherEncryptor := newTestKey(t)
	path, db := newSQLiteFixture(t, []string{
		encryptValue(t, encryptor, "sk-fits"),
		encryptValue(t, otherEncryptor, "sk-other-1"),
		"sk-plaintext",
		encryptValue(t, otherEncryptor, "sk-other-2"),
		"",
	}, []string{"sk-plaintext-token"})
	before := dumpRows(t, db.DB())
	t.Setenv("ENCRYPTION_KEY", key)

	out, err := runMigrateCLI(t, "encrypt", "--db", path)

	require.ErrorContains(t, err, "2 of 3 encrypted provider keys do not decrypt")
	assert.ErrorContains(t, err, "project-01, project-03")
	assert.ErrorContains(t, err, encryptionDocsPath)
	assert.Equal(t, before, dumpRows(t, db.DB()))
	assert.NotContains(t, out, startServerNotice)
	for _, secret := range []string{key, otherKey, "sk-", encryption.EncryptedPrefix} {
		assert.NotContains(t, out+err.Error(), secret)
	}
}

func TestMigrateEncrypt_RemovesPlaintextFromSQLiteFiles(t *testing.T) {
	const count = 45
	var apiKeys, tokens []string
	for i := range count {
		apiKeys = append(apiKeys, fmt.Sprintf("sk-invented-provider-key-%02d-%s", i, strings.Repeat("k", 100)))
		tokens = append(tokens, fmt.Sprintf("sk-invented-client-token-%02d", i))
	}
	secrets := append(append([]string{}, apiKeys...), tokens...)

	tests := map[string]func(t *testing.T, db *database.DB, encryptor *encryption.Encryptor){
		"fresh run": func(*testing.T, *database.DB, *encryption.Encryptor) {},
		// An interrupted run leaves some encrypted provider keys and all tokens in plaintext.
		"partly converted rows": func(t *testing.T, db *database.DB, encryptor *encryption.Encryptor) {
			for i := range 10 {
				_, err := db.DB().Exec("UPDATE projects SET api_key = ? WHERE id = ?",
					encryptValue(t, encryptor, apiKeys[i]), fmt.Sprintf("project-%02d", i))
				require.NoError(t, err)
			}
		},
		// An older version converted the rows and did not clean the file.
		"all rows already converted": func(t *testing.T, db *database.DB, encryptor *encryption.Encryptor) {
			_, _, err := encryptProjectAPIKeys(context.Background(), db, encryptor)
			require.NoError(t, err)
			_, _, err = hashTokens(context.Background(), db, encryption.NewTokenHasher())
			require.NoError(t, err)
		},
	}
	for name, prepare := range tests {
		t.Run(name, func(t *testing.T) {
			isolateMigrateEnv(t)
			key, encryptor := newTestKey(t)
			t.Setenv("ENCRYPTION_KEY", key)
			path, db := newSQLiteFixture(t, apiKeys, tokens)
			// Move the plaintext rows from the -wal file into the database file.
			_, err := db.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)")
			require.NoError(t, err)
			prepare(t, db, encryptor)
			require.NotEmpty(t, plaintextInFiles(t, path, secrets), "the fixture must hold plaintext")

			_, err = runMigrateCLI(t, "encrypt", "--db", path)
			require.NoError(t, err)

			assert.Empty(t, plaintextInFiles(t, path, secrets))
			projects, err := db.ListProjects(context.Background())
			require.NoError(t, err)
			require.Len(t, projects, count)
			for i, project := range projects {
				require.True(t, encryption.IsEncrypted(project.APIKey))
				plain, err := encryptor.Decrypt(project.APIKey)
				require.NoError(t, err)
				assert.Equal(t, apiKeys[i], plain)
			}
			hashed, plaintext, err := countTokenHashStatus(context.Background(), db)
			require.NoError(t, err)
			assert.Equal(t, count, hashed)
			assert.Zero(t, plaintext)
		})
	}
}

func TestMigrateEncrypt_FailsWhileOtherConnectionHoldsTransaction(t *testing.T) {
	tests := map[string]struct {
		apiKey  string
		begin   []string
		wantErr string
	}{
		"read transaction":  {"sk-invented", []string{"BEGIN", "SELECT COUNT(*) FROM projects"}, "another process uses the database"},
		"write transaction": {"", []string{"BEGIN IMMEDIATE"}, "failed to vacuum the database"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			isolateMigrateEnv(t)
			key, _ := newTestKey(t)
			t.Setenv("ENCRYPTION_KEY", key)
			path, db := newSQLiteFixture(t, []string{tt.apiKey}, nil)
			conn, err := db.DB().Conn(context.Background())
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			for _, statement := range tt.begin {
				_, err := conn.ExecContext(context.Background(), statement)
				require.NoError(t, err)
			}

			out, err := runMigrateCLI(t, "encrypt", "--db", path)
			require.ErrorContains(t, err, tt.wantErr)
			require.ErrorContains(t, err, stopAndRunAgain)
			assert.NotContains(t, out, startServerNotice)

			_, err = conn.ExecContext(context.Background(), "ROLLBACK")
			require.NoError(t, err)
			_, err = runMigrateCLI(t, "encrypt", "--db", path)
			require.NoError(t, err, "the recovery in the message must work")
			assert.Empty(t, plaintextInFiles(t, path, []string{"sk-invented"}))
		})
	}
}

func TestMigrateEncrypt_PrintsInstructions(t *testing.T) {
	for name, apiKeys := range map[string][]string{
		"encrypts a key":   {"sk-invented"},
		"encrypts nothing": nil,
	} {
		t.Run(name, func(t *testing.T) {
			isolateMigrateEnv(t)
			key, _ := newTestKey(t)
			t.Setenv("ENCRYPTION_KEY", key)
			path, _ := newSQLiteFixture(t, apiKeys, nil)

			out, err := runMigrateCLI(t, "encrypt", "--db", path)
			require.NoError(t, err)

			last := -1
			// Opening the database can already write, so the notice comes before the database line.
			for _, text := range []string{stopServerNotice, "Database: sqlite", "completed successfully", startServerNotice, replaceKeysNotice} {
				position := strings.Index(out, text)
				require.Greater(t, position, last, "%q is missing or out of order in:\n%s", text, out)
				last = position
			}
			assert.Contains(t, out, "backups can still contain them")
			assert.NotContains(t, out, key)
			assert.NotContains(t, out, "sk-invented")
		})
	}
}
