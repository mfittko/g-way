//go:build integration && (postgres || mysql)

package database

import (
	"context"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/gway/internal/audit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testAuditTrail checks what only a real PostgreSQL or MySQL can refuse.
func testAuditTrail(t *testing.T, db *DB) {
	ctx := context.Background()

	t.Run("outcomes", func(t *testing.T) { testAuditOutcomes(t, db) })

	t.Run("time filters", func(t *testing.T) {
		noon := time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)
		for _, offset := range []time.Duration{-time.Second, 0, 500 * time.Millisecond, time.Second} {
			event := audit.NewEvent("time_filter", "test", audit.ResultSuccess)
			event.Timestamp = noon.Add(offset)
			require.NoError(t, db.StoreAuditEvent(ctx, event))
		}
		end := noon.Add(500 * time.Millisecond)
		filters := AuditEventFilters{Action: "time_filter", StartTime: &noon, EndTime: &end}
		events, err := db.ListAuditEvents(ctx, filters)
		require.NoError(t, err)
		assert.Len(t, events, 2)
		count, err := db.CountAuditEvents(ctx, filters)
		require.NoError(t, err)
		assert.Equal(t, 2, count)
	})

	t.Run("hostile texts", func(t *testing.T) {
		logger, err := audit.NewLogger(audit.LoggerConfig{
			FilePath: filepath.Join(t.TempDir(), "audit.log"), DatabaseStore: db, EnableDatabase: true,
		})
		require.NoError(t, err)
		defer func() { _ = logger.Close() }()

		random := make([]byte, 70000) // the index of PostgreSQL refuses a long value that does not compress
		for i := range random {
			random[i] = byte('!' + rand.IntN(90))
		}
		for _, text := range []string{"a\x00b", "a\xffb", string(random), strings.Repeat("<", 70000), strings.Repeat("ü", 40000)} {
			event := audit.NewEvent("hostile", "test", audit.ResultSuccess).
				WithProjectID(text).WithRequestID(text).WithClientIP(text).
				WithEndpoint(text).WithUserAgent(text).WithReason(text).
				WithDetail("error", text).WithDetail("referer", text).WithDetail("client_request_id", text).
				WithDetail("url", text).WithDetail("prefix", text)
			require.NoError(t, logger.Log(event))
		}
		count, err := db.CountAuditEvents(ctx, AuditEventFilters{Action: "hostile"})
		require.NoError(t, err)
		assert.Equal(t, 5, count)
	})
}
