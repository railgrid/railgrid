/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package database is an add-on's Postgres database: its connection, from
// the environment the platform runs it in; its schema, as migrations built
// into the binary and applied when it starts; and its rows, which belong to
// workspaces.
//
// One add-on serves every workspace that bound it, from one database. So
// every table of an add-on carries the workspace a row belongs to, in a
// column named "workspace" (the workspace's kcp logical cluster, Call.Cluster
// and a reconcile request's ClusterName), and the rows are reached through
// the workspace they belong to:
//
//	ws := db.Workspace(call.Cluster)
//	rows, err := ws.Query(ctx, `SELECT id, body FROM entries WHERE workspace = $1 AND book = $2`, book)
//
// $1 is always the workspace, filled in by the handle; a statement that does
// not use it is refused before it is sent. Below that, every table with a
// workspace column gets a row-level security policy that shows a statement
// the rows of the workspace its handle is for, and nothing else, so a query
// that compares the wrong column still cannot reach another workspace's
// rows. Postgres does not apply that policy to a superuser: connected as
// one, the add-on says so in its log, and the scoping rests on the queries.
//
// What belongs here and what in kinds: the desired state and the status of
// what users manage is a kind, in kcp, which is its system of record, watched,
// authorized and visible to the assistant. The database is for what does not
// fit an object: history and events, collections too large or too queried to
// be objects, data derived from objects.
//
// Rows that belong to an object go with it: the add-on holds a finalizer on
// the object and deletes the rows before it lets go (the reference add-ons
// show how). kcp deletes every object of an add-on in a workspace before the
// workspace's binding of it goes, and every object of a workspace that is
// deleted, each waiting on its finalizers, so neither leaves such rows
// behind. Rows that belong to no object are not cleaned up that way: the
// add-on is not told reliably that a workspace unbound it. Keep every row
// owned by an object.
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/lib/pq"
	"k8s.io/klog/v2"
)

// EnvURL names the add-on's database, a Postgres URL
// (postgres://user:password@host:5432/database?sslmode=require). The
// platform sets it in a development sandbox and in production.
const EnvURL = "RAILGRID_ADDON_DATABASE_URL"

// EnvDisposable names the marker, "true", that the database holds nothing
// worth keeping: the platform sets it in a development sandbox, never in
// production. There a schema whose applied migrations no longer match the
// add-on's (one edited, renamed or removed since it was applied) is dropped
// and migrated again from the first, rather than refused: a sandbox's data is
// the developer's test data, and its migrations are still being written.
const EnvDisposable = "RAILGRID_ADDON_DATABASE_DISPOSABLE"

// WorkspaceColumn is the column of every table that says which workspace a
// row belongs to: the workspace's kcp logical cluster.
const WorkspaceColumn = "workspace"

// workspaceSetting is the setting the row-level security policies compare
// WorkspaceColumn with: the workspace of the handle a statement runs through.
const workspaceSetting = "railgrid.workspace"

// ErrNotReady is a statement made before the database is ready: before it
// was reached and migrated, or after it was closed.
var ErrNotReady = errors.New("the database is not ready")

// Options is an add-on's database.
type Options struct {
	// Migrations is its schema: files "<version>_<name>.sql" at the root,
	// such as 0001_create_entries.sql, applied in the order of their
	// versions, each once. An applied migration is never changed: a new one
	// changes what an earlier one made. Usually an embed.FS.
	Migrations fs.FS
	// URL is the database. Empty, EnvURL is read when the add-on starts.
	URL string
	// MaxConns bounds the pool; 10 when unset.
	MaxConns int
	// Disposable rebuilds a schema whose migrations diverged instead of
	// refusing it (EnvDisposable). Unset, EnvDisposable is read when the
	// add-on starts.
	Disposable bool
	// UnscopedTables lists tables that intentionally omit the workspace
	// column (such as opaque-token lookup tables used with ResolveWorkspace).
	// A table may also be opted out inside a migration SQL file with a
	// "-- railgrid:unscoped <table_name>" comment directive.
	UnscopedTables []string
}

// Option configures a DB created by New or Open, or migration checks via
// CheckMigrations.
type Option func(*Options)

// WithUnscopedTables explicitly opts tables out of the requirement that every
// user table in the schema carry a workspace column for row-level security
// (for example, an opaque-token lookup index used with ResolveWorkspace).
//
// Tables may also be opted out inside a migration SQL file using the comment
// directive:
//
//	-- railgrid:unscoped <table_name>
func WithUnscopedTables(tables ...string) Option {
	return func(o *Options) {
		o.UnscopedTables = append(o.UnscopedTables, tables...)
	}
}

// DB is an add-on's database. New makes one that is not connected yet: the
// add-on's server starts it (addon.Addon's Dependencies), and it is ready once
// it is reached and migrated. Open is that, at once.
type DB struct {
	opts       Options
	migrations []migration
	invalid    error

	mu     sync.RWMutex
	sql    *sql.DB
	reason error
	closed bool
}

// New is the database of opts, not connected. Its migrations are read now;
// a migration of a name Migrate cannot order is the reason it is not ready.
func New(opts Options, extra ...Option) *DB {
	opts.UnscopedTables = append([]string(nil), opts.UnscopedTables...)
	for _, opt := range extra {
		if opt != nil {
			opt(&opts)
		}
	}
	d := &DB{opts: opts, reason: errors.New("not started")}
	d.migrations, d.invalid = readMigrations(opts.Migrations)
	if d.invalid == nil {
		_, d.invalid = collectUnscoped(d.migrations, d.opts.UnscopedTables)
	}
	return d
}

// Open connects to the database of opts and migrates it, or fails.
func Open(ctx context.Context, opts Options, extra ...Option) (*DB, error) {
	d := New(opts, extra...)
	if d.invalid != nil {
		return nil, d.invalid
	}
	url, err := d.url()
	if err != nil {
		return nil, err
	}
	conn, err := d.connect(ctx, url)
	if err != nil {
		return nil, err
	}
	d.set(conn, nil)
	return d, nil
}

// Name is the database's name in the add-on's readiness.
func (d *DB) Name() string { return "database" }

// Start connects and migrates in the background, and tries again, backing
// off, until it has or ctx ends; then it closes the database. The add-on is
// not ready until then, and says why.
func (d *DB) Start(ctx context.Context) {
	log := klog.FromContext(ctx).WithName("database")
	if d.invalid != nil {
		d.set(nil, d.invalid)
		log.Error(d.invalid, "The migrations cannot be applied")
		return
	}
	url, err := d.url()
	if err != nil {
		// Nothing changes the environment of a running process: there is
		// nothing to try again.
		d.set(nil, err)
		log.Error(err, "The add-on has no database and is not ready")
		return
	}
	go func() {
		delay := time.Second
		for {
			conn, err := d.connect(ctx, url)
			if err == nil {
				d.set(conn, nil)
				log.Info("The database is migrated and ready", "migrations", len(d.migrations))
				break
			}
			d.set(nil, err)
			log.Error(err, "The database is not ready; trying again", "in", delay)
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(2*delay, 30*time.Second)
		}
		<-ctx.Done()
		_ = d.Close()
	}()
}

// Check says why the database is not ready, or nil: it answers a ping.
func (d *DB) Check() error {
	conn, err := d.conn()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := conn.PingContext(ctx); err != nil {
		return fmt.Errorf("the database does not answer: %w", err)
	}
	return nil
}

// Close closes the database.
func (d *DB) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	d.reason = errors.New("closed")
	if d.sql == nil {
		return nil
	}
	err := d.sql.Close()
	d.sql = nil
	return err
}

// Workspace is the database as the workspace cluster (a kcp logical
// cluster) sees it.
func (d *DB) Workspace(cluster string) Workspace { return Workspace{db: d, cluster: cluster} }

var sqlIdentPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// ResolveWorkspace looks up the kcp logical cluster name associated with an
// opaque key (such as a SHA-256 public-share token hash) in a dedicated
// lookup index table that holds no tenant content.
//
// Because migrate requires every user table to carry WorkspaceColumn
// ("workspace") unless explicitly opted out, and enforces FORCE ROW LEVEL
// SECURITY on every table that has that column, the lookup table MUST NOT use
// WorkspaceColumn as its workspace column and MUST be opted out via
// WithUnscopedTables or "-- railgrid:unscoped <table>"; passing
// workspaceColumn == WorkspaceColumn is rejected. Furthermore, Workspace.Forget
// only deletes rows from tables that have a WorkspaceColumn column, so the
// add-on is responsible for deleting index rows when a workspace is forgotten
// (for example, via an AFTER INSERT OR UPDATE OR DELETE trigger or ON DELETE
// CASCADE from a workspace-scoped table, or explicit deletion in its forget
// path).
//
// All subsequent reads must open db.Workspace(cluster) so tenant data remains
// governed by row-level security. Returns sql.ErrNoRows when the key is not
// found.
func (d *DB) ResolveWorkspace(ctx context.Context, table, keyColumn, workspaceColumn, key string) (string, error) {
	if !sqlIdentPattern.MatchString(table) || !sqlIdentPattern.MatchString(keyColumn) || !sqlIdentPattern.MatchString(workspaceColumn) {
		return "", fmt.Errorf("invalid lookup identifier")
	}
	if workspaceColumn == WorkspaceColumn {
		return "", fmt.Errorf("lookup workspace column must not be %q (tables with a %s column are RLS-scoped)", WorkspaceColumn, WorkspaceColumn)
	}
	if strings.TrimSpace(key) == "" {
		return "", sql.ErrNoRows
	}
	conn, err := d.conn()
	if err != nil {
		return "", err
	}
	q := `SELECT ` + pq.QuoteIdentifier(workspaceColumn) +
		` FROM ` + pq.QuoteIdentifier(table) +
		` WHERE ` + pq.QuoteIdentifier(keyColumn) + ` = $1 LIMIT 1`
	var cluster string
	if err := conn.QueryRowContext(ctx, q, key).Scan(&cluster); err != nil {
		return "", err
	}
	if !clusterPattern.MatchString(cluster) {
		return "", fmt.Errorf("lookup %s returned invalid workspace %q", table, cluster)
	}
	return cluster, nil
}

func (d *DB) url() (string, error) {
	if d.opts.URL != "" {
		return d.opts.URL, nil
	}
	if url := strings.TrimSpace(os.Getenv(EnvURL)); url != "" {
		return url, nil
	}
	return "", fmt.Errorf("%s is not set: this add-on keeps its data in Postgres and needs its database's URL (postgres://user:password@host:5432/database)", EnvURL)
}

func (d *DB) disposable() bool {
	return d.opts.Disposable || strings.TrimSpace(os.Getenv(EnvDisposable)) == "true"
}

func (d *DB) set(conn *sql.DB, reason error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		if conn != nil {
			_ = conn.Close()
		}
		return
	}
	d.sql, d.reason = conn, reason
}

func (d *DB) conn() (*sql.DB, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.sql == nil {
		return nil, fmt.Errorf("%w: %w", ErrNotReady, d.reason)
	}
	return d.sql, nil
}

// connect opens the pool, migrates, and returns the pool once it serves.
func (d *DB) connect(ctx context.Context, url string) (*sql.DB, error) {
	conn, err := sql.Open("postgres", url)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EnvURL, err)
	}
	maxConns := d.opts.MaxConns
	if maxConns <= 0 {
		maxConns = 10
	}
	conn.SetMaxOpenConns(maxConns)
	conn.SetMaxIdleConns(maxConns)
	conn.SetConnMaxLifetime(30 * time.Minute)
	if err := migrate(ctx, conn, d.migrations, d.disposable(), d.opts.UnscopedTables); err != nil {
		_ = conn.Close()
		return nil, err
	}
	var bypasses bool
	if err := conn.QueryRowContext(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&bypasses); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if bypasses {
		klog.FromContext(ctx).Info("The add-on connects to its database as a role that bypasses row-level security (a superuser): its rows are kept apart by its queries alone. Give it a role of its own that owns its tables.")
	}
	return conn, nil
}

// clusterPattern is a kcp logical cluster's name; a workspace path
// (root:org:team) is not one.
var clusterPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// usesWorkspace matches $1 and not $10.
var usesWorkspace = regexp.MustCompile(`\$1([^0-9]|$)`)

// Workspace is the database as one workspace sees it. Every statement runs
// in a transaction of its own (Tx runs several in one) with $1 bound to the
// workspace, and sees the rows of that workspace only.
type Workspace struct {
	db      *DB
	cluster string
}

// Cluster is the workspace's kcp logical cluster: the value of the
// workspace column of its rows.
func (w Workspace) Cluster() string { return w.cluster }

// Exec runs a statement that returns no rows, such as an INSERT or a
// DELETE. $1 is the workspace; args are $2 onwards.
func (w Workspace) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	var result sql.Result
	err := w.Tx(ctx, func(tx *Tx) error {
		var err error
		result, err = tx.Exec(ctx, query, args...)
		return err
	})
	return result, err
}

// Query runs a statement that returns rows. $1 is the workspace; args are
// $2 onwards. The rows hold a connection until they are closed.
func (w Workspace) Query(ctx context.Context, query string, args ...any) (*Rows, error) {
	if err := checkQuery(query); err != nil {
		return nil, err
	}
	tx, err := w.begin(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, query, append([]any{w.cluster}, args...)...)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return &Rows{Rows: rows, tx: tx}, nil
}

// QueryRow runs a statement that returns at most one row, read by the Row's
// Scan. $1 is the workspace; args are $2 onwards.
func (w Workspace) QueryRow(ctx context.Context, query string, args ...any) *Row {
	if err := checkQuery(query); err != nil {
		return &Row{err: err}
	}
	return &Row{scan: func(dest ...any) error {
		return w.Tx(ctx, func(tx *Tx) error { return tx.QueryRow(ctx, query, args...).Scan(dest...) })
	}}
}

// Tx runs fn in one transaction, committed when fn returns nil and rolled
// back otherwise.
func (w Workspace) Tx(ctx context.Context, fn func(tx *Tx) error) error {
	tx, err := w.begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(&Tx{tx: tx, cluster: w.cluster}); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Forget deletes every row of the workspace, from every table with a
// workspace column.
func (w Workspace) Forget(ctx context.Context) error {
	return w.Tx(ctx, func(tx *Tx) error {
		tables, err := scopedTables(ctx, tx.tx)
		if err != nil {
			return err
		}
		for _, table := range tables {
			if _, err := tx.Exec(ctx, `DELETE FROM `+pq.QuoteIdentifier(table)+` WHERE `+WorkspaceColumn+` = $1`); err != nil {
				return fmt.Errorf("forgetting the workspace's rows of %s: %w", table, err)
			}
		}
		return nil
	})
}

// begin starts a transaction in which the row-level security policies show
// the workspace's rows.
func (w Workspace) begin(ctx context.Context) (*sql.Tx, error) {
	if !clusterPattern.MatchString(w.cluster) {
		return nil, fmt.Errorf("%q is not a workspace's logical cluster", w.cluster)
	}
	conn, err := w.db.conn()
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('`+workspaceSetting+`', $1, true)`, w.cluster); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

// Tx is one transaction of a Workspace. Its statements bind $1 to the
// workspace, as the Workspace's do.
type Tx struct {
	tx      *sql.Tx
	cluster string
}

// Exec is Workspace.Exec in the transaction.
func (t *Tx) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := checkQuery(query); err != nil {
		return nil, err
	}
	return t.tx.ExecContext(ctx, query, append([]any{t.cluster}, args...)...)
}

// Query is Workspace.Query in the transaction. The rows must be closed
// before the transaction's next statement.
func (t *Tx) Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := checkQuery(query); err != nil {
		return nil, err
	}
	return t.tx.QueryContext(ctx, query, append([]any{t.cluster}, args...)...)
}

// QueryRow is Workspace.QueryRow in the transaction.
func (t *Tx) QueryRow(ctx context.Context, query string, args ...any) *Row {
	if err := checkQuery(query); err != nil {
		return &Row{err: err}
	}
	row := t.tx.QueryRowContext(ctx, query, append([]any{t.cluster}, args...)...)
	return &Row{scan: row.Scan}
}

// Rows are the rows of a Workspace's Query. Close ends their transaction.
type Rows struct {
	*sql.Rows
	tx *sql.Tx
}

// Close closes the rows and commits their transaction.
func (r *Rows) Close() error {
	if err := r.Rows.Close(); err != nil {
		_ = r.tx.Rollback()
		return err
	}
	return r.tx.Commit()
}

// Row is the row of a QueryRow.
type Row struct {
	err  error
	scan func(dest ...any) error
}

// Scan copies the row's columns into dest. No row is sql.ErrNoRows.
func (r *Row) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return r.scan(dest...)
}

// checkQuery refuses a statement that does not use $1, the workspace: it
// cannot be scoped to it.
func checkQuery(query string) error {
	if !usesWorkspace.MatchString(query) {
		return fmt.Errorf("the statement does not use $1, the workspace (WHERE %s = $1, or VALUES ($1, ...)): %.120s", WorkspaceColumn, query)
	}
	return nil
}
