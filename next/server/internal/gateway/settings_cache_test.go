package gateway

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// countSettingsReads counts the queries of the settings table on db from
// now on.
func countSettingsReads(t *testing.T, db *store.DB) *atomic.Int64 {
	var n atomic.Int64
	name := "count_settings_reads_" + t.Name()
	require.NoError(t, db.Gorm.Callback().Row().After("gorm:row").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "settings" {
			n.Add(1)
		}
	}))
	require.NoError(t, db.Gorm.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "settings" {
			n.Add(1)
		}
	}))
	t.Cleanup(func() {
		_ = db.Gorm.Callback().Row().Remove(name)
		_ = db.Gorm.Callback().Query().Remove(name)
	})
	return &n
}

func setGatewayRow(t *testing.T, db *store.DB, doc string) {
	t.Helper()
	_, err := db.SQL.ExecContext(context.Background(), `INSERT INTO settings (key, value) VALUES ('gateway', $1)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, doc)
	require.NoError(t, err)
}

// The five rows are read in one statement; past the TTL the old snapshot
// serves while one background read refreshes it.
func TestSettingsCacheOneReadStaleWhileRevalidate(t *testing.T) {
	db := testutil.DB(t)
	reads := countSettingsReads(t, db)
	c := newSettingsCache(db)
	setGatewayRow(t, db, `{"max_attempts": 4}`)
	ctx := context.Background()
	require.Equal(t, 4, c.get(ctx).gateway.MaxAttempts)
	require.EqualValues(t, 1, reads.Load(), "one statement for all rows")

	c.snap.SetTTL(0)
	setGatewayRow(t, db, `{"max_attempts": 6}`)
	require.Equal(t, 4, c.get(ctx).gateway.MaxAttempts, "stale: the old snapshot without waiting")
	require.Eventually(t, func() bool {
		s, ok := c.snap.Peek()
		return ok && s.gateway.MaxAttempts == 6
	}, 5*time.Second, time.Millisecond)
}

// config:changed is seen at once: after an invalidation the next request
// waits for a read, even when the snapshot was stale anyway.
func TestSettingsCacheInvalidationReadsAtOnce(t *testing.T) {
	db := testutil.DB(t)
	c := newSettingsCache(db)
	ctx := context.Background()
	require.Equal(t, 3, c.get(ctx).gateway.MaxAttempts)
	setGatewayRow(t, db, `{"max_attempts": 7}`)
	c.invalidate()
	require.Equal(t, 7, c.get(ctx).gateway.MaxAttempts)

	c.snap.SetTTL(0)
	setGatewayRow(t, db, `{"max_attempts": 8}`)
	c.invalidate()
	require.Equal(t, 8, c.get(ctx).gateway.MaxAttempts, "no stale answer after an invalidation")
}

// Before any read succeeded a failed read is a missing failure policy (the
// request gets 503) with the default rows; once read, a failed refresh
// keeps the snapshot.
func TestSettingsCacheReadFailure(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	c := newSettingsCache(db)
	_, err := db.SQL.ExecContext(ctx, `ALTER TABLE settings RENAME TO settings_off`)
	require.NoError(t, err)
	s := c.get(ctx)
	require.Error(t, s.failurePolicyErr)
	require.Equal(t, defaultGatewaySettings(), s.gateway)
	_, err = db.SQL.ExecContext(ctx, `ALTER TABLE settings_off RENAME TO settings`)
	require.NoError(t, err)
	c.invalidate()
	setGatewayRow(t, db, `{"max_attempts": 5}`)
	s = c.get(ctx)
	require.NoError(t, s.failurePolicyErr)
	require.Equal(t, 5, s.gateway.MaxAttempts)

	c.snap.SetTTL(0)
	_, err = db.SQL.ExecContext(ctx, `ALTER TABLE settings RENAME TO settings_off`)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.SQL.ExecContext(ctx, `ALTER TABLE settings_off RENAME TO settings`) })
	for range 3 {
		s = c.get(ctx)
		require.NoError(t, s.failurePolicyErr, "the last snapshot keeps serving")
		require.Equal(t, 5, s.gateway.MaxAttempts)
		time.Sleep(5 * time.Millisecond)
	}
}
