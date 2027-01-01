package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/joho/godotenv"
	"github.com/mfittko/gway/internal/database"
	"github.com/mfittko/gway/internal/encryption"
	"github.com/mfittko/gway/internal/proxy"
	"github.com/spf13/cobra"
)

// migrateEncryptCmd encrypts existing plaintext data
var migrateEncryptCmd = &cobra.Command{
	Use:   "encrypt",
	Short: "Encrypt existing plaintext sensitive data",
	Long: `Encrypt existing plaintext API keys and hash existing tokens.

This command opens the database that DB_DRIVER, DATABASE_URL and DATABASE_PATH
select, also when they are only in the .env file. It then:
- Encrypts plaintext API keys using AES-256-GCM
- Hashes plaintext tokens using SHA-256
- Removes the former plaintext values from the SQLite files

A new run with the same key skips converted data and completes an interrupted run.

Follow this order:
1. Save the ENCRYPTION_KEY in a safe place. Data cannot be decrypted without it.
2. Stop the server.
3. Make a backup of the database.
4. Run this command with the saved key.
5. Start the server with this key only after the command reports success.
6. Replace the provider keys that were stored in plaintext.
7. Delete the backup, because it contains the secrets in plaintext.

See docs/security/encryption.md for the backup commands and the recovery.

Example, with ENCRYPTION_KEY in the environment or in the .env file:
  gway migrate encrypt`,
	RunE: runMigrateEncrypt,
}

// migrateEncryptStatsCmd shows encryption status of the database
var migrateEncryptStatsCmd = &cobra.Command{
	Use:   "encrypt-status",
	Short: "Show encryption status of database",
	Long:  `Display statistics about encrypted vs plaintext data in the database.`,
	RunE:  runMigrateEncryptStats,
}

func init() {
	// Add encrypt commands to migrate
	migrateCmd.AddCommand(migrateEncryptCmd)
	migrateCmd.AddCommand(migrateEncryptStatsCmd)
}

func runMigrateEncrypt(cmd *cobra.Command, args []string) error {
	loadEnvFile(serverEnvFile)

	// Check for encryption key
	encryptionKey := os.Getenv("ENCRYPTION_KEY")
	if encryptionKey == "" {
		return fmt.Errorf("ENCRYPTION_KEY environment variable is required\n" +
			"Generate one with: openssl rand -base64 32")
	}

	// Create encryptor
	encryptor, err := encryption.NewEncryptorFromBase64Key(encryptionKey)
	if err != nil {
		return fmt.Errorf("failed to create encryptor: %w\n"+
			"Make sure ENCRYPTION_KEY is a valid base64-encoded 32-byte key", err)
	}

	// Create hasher for tokens
	hasher := encryption.NewTokenHasher()

	// Opening the database can already write, because it applies the schema.
	fmt.Println("The server must be stopped while this command runs, and it must stay stopped until the command reports success.")

	// Open database
	db, err := openDatabaseForEncryption(cmd)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			fmt.Printf("Warning: Failed to close database: %v\n", closeErr)
		}
	}()

	ctx := context.Background()

	encryptedKeys, failedIDs, err := findUndecryptableProjects(ctx, db, encryptor)
	if err != nil {
		return fmt.Errorf("failed to check the encrypted provider keys: %w", err)
	}
	if len(failedIDs) > 0 {
		return fmt.Errorf("%d of %d encrypted provider keys do not decrypt with ENCRYPTION_KEY, no row was changed\n"+
			"Projects: %s\n"+
			"See \"Recovery\" in docs/security/encryption.md", len(failedIDs), encryptedKeys, strings.Join(failedIDs, ", "))
	}

	// Encrypt API keys
	fmt.Println("Encrypting API keys...")
	projectsEncrypted, projectsSkipped, err := encryptProjectAPIKeys(ctx, db, encryptor)
	if err != nil {
		return fmt.Errorf("failed to encrypt API keys: %w", err)
	}
	fmt.Printf("  API keys: %d encrypted, %d already encrypted (skipped)\n", projectsEncrypted, projectsSkipped)

	// Hash tokens
	fmt.Println("Hashing tokens...")
	tokensHashed, tokensSkipped, err := hashTokens(ctx, db, hasher)
	if err != nil {
		return fmt.Errorf("failed to hash tokens: %w", err)
	}
	fmt.Printf("  Tokens: %d hashed, %d already hashed (skipped)\n", tokensHashed, tokensSkipped)

	// Run this also when no value changed: an interrupted run or an older version can have left plaintext in the files.
	if db.Driver() == database.DriverSQLite {
		if err := purgeSQLitePlaintext(ctx, db); err != nil {
			return err
		}
	}

	fmt.Println("\nEncryption migration completed successfully!")
	fmt.Println("Next steps:")
	fmt.Println("1. Start the server with this ENCRYPTION_KEY.")
	fmt.Println("2. Replace the provider keys that were stored in plaintext, because backups can still contain them.")
	return nil
}

func runMigrateEncryptStats(cmd *cobra.Command, args []string) error {
	loadEnvFile(serverEnvFile)

	// Open database
	db, err := openDatabaseForEncryption(cmd)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			fmt.Printf("Warning: Failed to close database: %v\n", closeErr)
		}
	}()

	ctx := context.Background()

	// Count encrypted vs plaintext API keys
	encryptedKeys, plaintextKeys, err := countProjectEncryptionStatus(ctx, db)
	if err != nil {
		return fmt.Errorf("failed to count API key encryption status: %w", err)
	}

	// Count hashed vs plaintext tokens
	hashedTokens, plaintextTokens, err := countTokenHashStatus(ctx, db)
	if err != nil {
		return fmt.Errorf("failed to count token hash status: %w", err)
	}

	fmt.Println("Database Encryption Status")
	fmt.Println("==========================")
	fmt.Printf("\nAPI Keys:\n")
	fmt.Printf("  Encrypted: %d\n", encryptedKeys)
	fmt.Printf("  Plaintext: %d\n", plaintextKeys)
	if plaintextKeys > 0 {
		fmt.Printf("  ⚠️  Warning: %d API keys are stored in plaintext\n", plaintextKeys)
	} else if encryptedKeys > 0 {
		fmt.Printf("  ✓ All API keys are encrypted\n")
	}

	fmt.Printf("\nTokens:\n")
	fmt.Printf("  Hashed: %d\n", hashedTokens)
	fmt.Printf("  Plaintext: %d\n", plaintextTokens)
	if plaintextTokens > 0 {
		fmt.Printf("  ⚠️  Warning: %d tokens are stored in plaintext\n", plaintextTokens)
	} else if hashedTokens > 0 {
		fmt.Printf("  ✓ All tokens are hashed\n")
	}

	return nil
}

// loadEnvFile loads a .env file if it exists. Variables that are already set win.
func loadEnvFile(path string) {
	if _, err := os.Stat(path); err != nil {
		return
	}
	if err := godotenv.Load(path); err != nil {
		// The parse error quotes the content of the file, so it can show secrets.
		log.Printf("Warning: Error loading %s file: the file is not readable or has a syntax error", path)
	}
}

// openDatabaseForEncryption opens the database that the server uses. It never creates a SQLite file.
func openDatabaseForEncryption(cmd *cobra.Command) (*database.DB, error) {
	dbConfig := database.ConfigFromEnv()
	dbFlagSet := cmd.Flags().Changed("db")

	if dbConfig.Driver == database.DriverSQLite {
		if dbFlagSet {
			dbConfig.Path = databasePath
		}
		fmt.Printf("Database: %s (%s)\n", dbConfig.Driver, dbConfig.Path)
		if _, err := os.Stat(dbConfig.Path); err != nil {
			return nil, fmt.Errorf("failed to find the SQLite database, check DATABASE_PATH or --db: %w", err)
		}
	} else {
		if dbFlagSet {
			return nil, fmt.Errorf("--db selects a SQLite file, but DB_DRIVER is %s; remove --db or change DB_DRIVER", dbConfig.Driver)
		}
		fmt.Printf("Database: %s\n", dbConfig.Driver)
	}

	db, err := database.NewFromConfig(dbConfig)
	if err != nil {
		// Open and ping errors of the server drivers can quote parts of DATABASE_URL, also the password.
		// Errors of the later migrations and of a driver that is not compiled in do not start with these texts.
		if dbConfig.Driver != database.DriverSQLite &&
			(strings.HasPrefix(err.Error(), "failed to open ") || strings.HasPrefix(err.Error(), "failed to ping ")) {
			return nil, fmt.Errorf("failed to open %s database: DATABASE_URL is not valid, or the database server is not reachable", dbConfig.Driver)
		}
		return nil, fmt.Errorf("failed to open %s database: %w", dbConfig.Driver, err)
	}

	return db, nil
}

// findUndecryptableProjects returns the number of encrypted provider keys
// and the IDs of the projects whose key does not decrypt with the encryptor.
func findUndecryptableProjects(ctx context.Context, db *database.DB, encryptor *encryption.Encryptor) (encrypted int, failedIDs []string, err error) {
	projects, err := db.ListProjects(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to list projects: %w", err)
	}

	for _, project := range projects {
		if !encryption.IsEncrypted(project.APIKey) {
			continue
		}
		encrypted++
		if _, err := encryptor.Decrypt(project.APIKey); err != nil {
			failedIDs = append(failedIDs, project.ID)
		}
	}

	return encrypted, failedIDs, nil
}

// purgeSQLitePlaintext removes former values from the free space of the database file and from the -wal file.
func purgeSQLitePlaintext(ctx context.Context, db *database.DB) error {
	const recovery = "Former plaintext values can still be in the database files. Stop the server and run the command again"

	if _, err := db.DB().ExecContext(ctx, "VACUUM"); err != nil {
		return fmt.Errorf("failed to vacuum the database: %w\n%s. "+
			"VACUUM needs free disk space of up to twice the size of the database file", err, recovery)
	}

	// VACUUM writes the new pages to the -wal file. The old pages stay in the database file until this checkpoint.
	// SQLite reports a checkpoint that another connection blocks only in the busy column.
	var busy, walPages, checkpointedPages int
	if err := db.DB().QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &walPages, &checkpointedPages); err != nil {
		return fmt.Errorf("failed to checkpoint the database: %w\n%s", err, recovery)
	}
	if busy != 0 {
		return fmt.Errorf("another process uses the database.\n%s", recovery)
	}

	return nil
}

func encryptProjectAPIKeys(ctx context.Context, db *database.DB, encryptor *encryption.Encryptor) (encrypted, skipped int, err error) {
	// List all projects
	projects, err := db.ListProjects(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to list projects: %w", err)
	}

	for _, project := range projects {
		// Skip if already encrypted
		if encryption.IsEncrypted(project.APIKey) {
			skipped++
			continue
		}

		// Skip empty API keys
		if project.APIKey == "" {
			skipped++
			continue
		}

		// Encrypt the API key
		encryptedKey, err := encryptor.Encrypt(project.APIKey)
		if err != nil {
			return encrypted, skipped, fmt.Errorf("failed to encrypt API key for project %s: %w", project.ID, err)
		}

		// Update the project with encrypted key
		if err := db.UpdateProject(ctx, project.ID, proxy.ProjectUpdate{APIKey: &encryptedKey}); err != nil {
			return encrypted, skipped, fmt.Errorf("failed to update project %s: %w", project.ID, err)
		}

		encrypted++
	}

	return encrypted, skipped, nil
}

func hashTokens(ctx context.Context, db *database.DB, hasher *encryption.TokenHasher) (hashed, skipped int, err error) {
	// Get underlying database connection for direct SQL access
	sqlDB := db.DB()
	if sqlDB == nil {
		return 0, 0, fmt.Errorf("failed to get database connection")
	}

	// Query all tokens
	rows, err := sqlDB.QueryContext(ctx, "SELECT token, project_id FROM tokens")
	if err != nil {
		return 0, 0, fmt.Errorf("failed to query tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type tokenRecord struct {
		token     string
		projectID string
	}
	var tokens []tokenRecord

	for rows.Next() {
		var t tokenRecord
		if err := rows.Scan(&t.token, &t.projectID); err != nil {
			return 0, 0, fmt.Errorf("failed to scan token: %w", err)
		}
		tokens = append(tokens, t)
	}
	if err := rows.Err(); err != nil {
		return 0, 0, fmt.Errorf("error iterating tokens: %w", err)
	}

	for _, t := range tokens {
		// Skip if already hashed (SHA-256 produces 64 hex characters)
		// Validate both length and hex content to avoid skipping plaintext 64-char tokens
		if len(t.token) == 64 && encryption.IsHexString(t.token) {
			skipped++
			continue
		}

		// Hash the token
		hashedToken := hasher.CreateLookupKey(t.token)

		// Update the token with hashed value
		_, err := db.ExecContextRebound(ctx,
			"UPDATE tokens SET token = ? WHERE token = ?",
			hashedToken, t.token)
		if err != nil {
			return hashed, skipped, fmt.Errorf("failed to update token: %w", err)
		}

		hashed++
	}

	return hashed, skipped, nil
}

func countProjectEncryptionStatus(ctx context.Context, db *database.DB) (encrypted, plaintext int, err error) {
	projects, err := db.ListProjects(ctx)
	if err != nil {
		return 0, 0, err
	}

	for _, project := range projects {
		if encryption.IsEncrypted(project.APIKey) {
			encrypted++
		} else if project.APIKey != "" {
			plaintext++
		}
	}

	return encrypted, plaintext, nil
}

func countTokenHashStatus(ctx context.Context, db *database.DB) (hashed, plaintext int, err error) {
	sqlDB := db.DB()
	if sqlDB == nil {
		return 0, 0, fmt.Errorf("failed to get database connection")
	}

	rows, err := sqlDB.QueryContext(ctx, "SELECT token FROM tokens")
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			return 0, 0, err
		}

		// SHA-256 produces 64 hex characters - validate both length and hex content
		if len(token) == 64 && encryption.IsHexString(token) {
			hashed++
		} else {
			plaintext++
		}
	}

	return hashed, plaintext, rows.Err()
}
