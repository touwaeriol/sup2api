package migrations_test

import (
	"context"
	"io/fs"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/migrations"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// migrationDB is a database through the core migration before id, to seed
// and then run id and the migrations of fsys after it on.
type migrationDB struct {
	t    *testing.T
	ctx  context.Context
	db   *store.DB
	id   string
	fsys fs.FS
}

func newMigrationDB(t *testing.T, id string) *migrationDB {
	return &migrationDB{t: t, ctx: t.Context(), db: testutil.DBThrough(t, migrationBefore(t, id)), id: id, fsys: migrations.FS}
}

// upTo makes m run no migration after last: the test of a migration whose
// rows a later one rewrites.
func (m *migrationDB) upTo(last string) *migrationDB {
	m.fsys = testutil.MigrationsThrough(m.t, last)
	return m
}

// exec runs sql, which must succeed.
func (m *migrationDB) exec(sql string) {
	m.t.Helper()
	require.NoError(m.t, m.try(sql))
}

// try runs sql and returns its error.
func (m *migrationDB) try(sql string) error {
	_, err := m.db.SQL.ExecContext(m.ctx, sql)
	return err
}

// read is the one value sql selects, as text.
func (m *migrationDB) read(sql string) (v string) {
	m.t.Helper()
	require.NoError(m.t, m.db.SQL.QueryRowContext(m.ctx, sql).Scan(&v))
	return v
}

// rows is the text of each row of sql, sorted bytewise (COLLATE "C", so the
// order does not depend on the database's collation) and joined by ", ".
func (m *migrationDB) rows(sql string) string {
	m.t.Helper()
	return m.read(`SELECT coalesce(string_agg(x, ', ' ORDER BY x COLLATE "C"), '') FROM (` + sql + `) r(x)`)
}

// migrate runs the pending migrations and returns those it ran.
func (m *migrationDB) migrate() []string {
	m.t.Helper()
	done, err := m.migrateErr()
	require.NoError(m.t, err)
	return done
}

// migrateErr runs the pending migrations and returns those it ran and the
// error that stopped them.
func (m *migrationDB) migrateErr() ([]string, error) {
	return store.Migrate(m.ctx, m.db, m.fsys, store.CoreTracker{}, store.MigrateOptions{LockKey: store.CoreMigrationLockKey})
}

// migrateFirst runs the migrations from id on for the first time.
func (m *migrationDB) migrateFirst() {
	m.t.Helper()
	names, err := fs.Glob(m.fsys, "*.sql")
	require.NoError(m.t, err)
	require.Contains(m.t, names, m.id)
	require.Equal(m.t, names[slices.Index(names, m.id):], m.migrate())
}

// rerun forgets id and runs it again, alone.
func (m *migrationDB) rerun() {
	m.t.Helper()
	m.exec(`DELETE FROM schema_migrations WHERE id = '` + m.id + `'`)
	require.Equal(m.t, []string{m.id}, m.migrate())
}
