package database

import (
	"context"
	"testing"

	"github.com/mfittko/gway/internal/token"
	"github.com/stretchr/testify/require"
)

func TestStoreErrors_Token(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, store := context.Background(), NewDBTokenStoreAdapter(db)

	// A token that another process deleted
	require.ErrorIs(t, store.IncrementTokenUsage(ctx, "deleted"), token.ErrTokenNotFound)

	require.NoError(t, db.Close())
	err := store.IncrementTokenUsage(ctx, "deleted")
	require.Error(t, err)
	require.NotErrorIs(t, err, token.ErrTokenNotFound)
}
