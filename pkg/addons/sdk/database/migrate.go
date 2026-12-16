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

package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/lib/pq"
	"k8s.io/klog/v2"
)

// migrationsTable records the migrations applied to a schema: their version,
// name and a checksum of their content.
const migrationsTable = "railgrid_migrations"

// policyName is the row-level security policy every table with a workspace
// column gets.
const policyName = "railgrid_workspace"

// migrationName is "<version>_<name>.sql": digits, then a name. A migration
// is known by its file name without .sql.
var migrationName = regexp.MustCompile(`^([0-9]+)_([a-z0-9_]+)\.sql$`)

type migration struct {
	version  int64
	name     string
	sql      string
	checksum string
}

// CheckMigrations reports what is wrong with migrations, as the add-on
// would when it starts: a file of another name, two of one version, one that
// is empty. An add-on's tests call it, so that a mistake fails `go test`
// rather than the running add-on.
func CheckMigrations(migrations fs.FS) error {
	_, err := readMigrations(migrations)
	return err
}

func readMigrations(files fs.FS) ([]migration, error) {
	if files == nil {
		return nil, nil
	}
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, fmt.Errorf("reading the migrations: %w", err)
	}
	var out []migration
	versions := map[int64]string{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := migrationName.FindStringSubmatch(entry.Name())
		if match == nil {
			return nil, fmt.Errorf("migration %s: a migration is named <version>_<name>.sql, such as 0001_create_entries.sql (lowercase letters, digits and _)", entry.Name())
		}
		version, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("migration %s: the version is a positive number", entry.Name())
		}
		if other, ok := versions[version]; ok {
			return nil, fmt.Errorf("migrations %s and %s have the same version %d", other, entry.Name(), version)
		}
		versions[version] = entry.Name()
		content, err := fs.ReadFile(files, entry.Name())
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(content)) == "" {
			return nil, fmt.Errorf("migration %s is empty", entry.Name())
		}
		sum := sha256.Sum256(content)
		out = append(out, migration{version: version, name: strings.TrimSuffix(entry.Name(), ".sql"), sql: string(content), checksum: hex.EncodeToString(sum[:])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

// migrate brings the database's current schema to migrations, in one
// transaction under an advisory lock of the schema: replicas starting
// together, and a development sandbox restarting on every change, apply each
// migration once, and a migration that fails leaves nothing behind. Then
// every table with a workspace column is scoped to the workspace of the
// statements made on it (scope).
//
// A migration applied before is checked against its checksum and never run
// again: changing it fails here, by name. A migration the database has and
// the binary has not is a database ahead of the binary (an older image,
// rolled back): that is said, and the binary serves on.
//
// A disposable database (a development sandbox's, EnvDisposable) is not held
// to its history: when an applied migration was edited, or the binary no
// longer has one, the schema is dropped and every migration applied again,
// in the same transaction, and the log says which migration made it so.
func migrate(ctx context.Context, conn *sql.DB, migrations []migration, disposable bool) error {
	log := klog.FromContext(ctx).WithName("database")
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("reaching the database: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('`+migrationsTable+`.' || current_schema()))`); err != nil {
		return fmt.Errorf("waiting for the migrations lock: %w", err)
	}
	applied, err := appliedMigrations(ctx, tx)
	if err != nil {
		return err
	}
	if diverged := divergence(migrations, applied, disposable); diverged != nil {
		if !disposable {
			return diverged
		}
		log.Info("The development database's migrations diverged from the add-on's: dropping its schema and migrating it again from the first; its rows are gone", "reason", diverged.Error())
		if err := reset(ctx, tx); err != nil {
			return err
		}
		applied = map[int64]migration{}
	}

	var pending []migration
	known := map[int64]bool{}
	for _, m := range migrations {
		known[m.version] = true
		if _, ok := applied[m.version]; !ok {
			pending = append(pending, m)
		}
	}
	for version, m := range applied {
		if !known[version] {
			log.Info("The database has a migration this binary does not: it was migrated by a newer one", "migration", m.name, "version", version)
		}
	}

	if len(pending) > 0 {
		// A migration sees every workspace's rows: one that moves data must.
		// The tables are scoped again below, before anything commits, so no
		// other statement sees them unscoped.
		if err := unscope(ctx, tx); err != nil {
			return err
		}
	}
	for _, m := range pending {
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+migrationsTable+` (version, name, checksum) VALUES ($1, $2, $3)`, m.version, m.name, m.checksum); err != nil {
			return err
		}
		log.Info("Applied a migration", "migration", m.name)
	}
	if err := scope(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// appliedMigrations creates the migrations table when the schema has none,
// and returns what it records.
func appliedMigrations(ctx context.Context, tx *sql.Tx) (map[int64]migration, error) {
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+migrationsTable+` (
		version bigint PRIMARY KEY,
		name text NOT NULL,
		checksum text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return nil, fmt.Errorf("creating %s: %w", migrationsTable, err)
	}
	applied := map[int64]migration{}
	rows, err := tx.QueryContext(ctx, `SELECT version, name, checksum FROM `+migrationsTable)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var m migration
		if err := rows.Scan(&m.version, &m.name, &m.checksum); err != nil {
			_ = rows.Close()
			return nil, err
		}
		applied[m.version] = m
	}
	return applied, rows.Close()
}

// divergence is why applied is not a history of migrations, or nil: an
// applied migration was edited since. To a disposable database an applied
// migration the binary no longer has (renamed, renumbered or deleted) is one
// too; an ordinary database takes that for a newer binary's (migrate).
func divergence(migrations []migration, applied map[int64]migration, disposable bool) error {
	known := map[int64]bool{}
	for _, m := range migrations {
		known[m.version] = true
		if was, ok := applied[m.version]; ok && was.checksum != m.checksum {
			return fmt.Errorf("migration %s was changed after it was applied: an applied migration is never edited; undo the change and add a new migration that makes it", m.name)
		}
	}
	if !disposable {
		return nil
	}
	var removed []int64
	for version := range applied {
		if !known[version] {
			removed = append(removed, version)
		}
	}
	if len(removed) == 0 {
		return nil
	}
	slices.Sort(removed)
	return fmt.Errorf("migration %s was applied and the add-on no longer has it", applied[removed[0]].name)
}

// reset drops the current schema with everything in it and creates it again,
// owned by the add-on's role, with an empty migrations table. The add-on's
// role may: it owns its database, and so the schema public, which belongs to
// the database's owner.
func reset(ctx context.Context, tx *sql.Tx) error {
	var schema string
	if err := tx.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		return fmt.Errorf("finding the schema to drop: %w", err)
	}
	name := pq.QuoteIdentifier(schema)
	if _, err := tx.ExecContext(ctx, `DROP SCHEMA `+name+` CASCADE`); err != nil {
		return fmt.Errorf("dropping the development database's schema %s: %w", schema, err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE SCHEMA `+name); err != nil {
		return fmt.Errorf("creating the development database's schema %s again: %w", schema, err)
	}
	_, err := appliedMigrations(ctx, tx)
	return err
}

// scopedTables are the tables of the current schema with a workspace column.
func scopedTables(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.relname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p')
		  AND a.attname = $1 AND NOT a.attisdropped
		ORDER BY c.relname`, WorkspaceColumn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, err
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}

// scope gives every table with a workspace column row-level security that
// shows a statement the rows of its workspace only, forced on the table's
// owner, which the add-on connects as. Only what is missing is changed: a
// start with nothing to migrate takes no table lock.
func scope(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity,
			EXISTS (SELECT 1 FROM pg_policy p WHERE p.polrelid = c.oid AND p.polname = $2)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p')
		  AND a.attname = $1 AND NOT a.attisdropped`, WorkspaceColumn, policyName)
	if err != nil {
		return err
	}
	type table struct {
		name                  string
		enabled, forced, have bool
	}
	var tables []table
	for rows.Next() {
		var t table
		if err := rows.Scan(&t.name, &t.enabled, &t.forced, &t.have); err != nil {
			_ = rows.Close()
			return err
		}
		tables = append(tables, t)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, t := range tables {
		name := pq.QuoteIdentifier(t.name)
		var statements []string
		if !t.enabled {
			statements = append(statements, `ALTER TABLE `+name+` ENABLE ROW LEVEL SECURITY`)
		}
		if !t.forced {
			statements = append(statements, `ALTER TABLE `+name+` FORCE ROW LEVEL SECURITY`)
		}
		if !t.have {
			predicate := WorkspaceColumn + ` = current_setting('` + workspaceSetting + `', true)`
			statements = append(statements, `CREATE POLICY `+policyName+` ON `+name+` USING (`+predicate+`) WITH CHECK (`+predicate+`)`)
		}
		for _, statement := range statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("scoping %s to its workspaces: %w", t.name, err)
			}
		}
	}
	return nil
}

// unscope lifts the policy off the table's owner for the rest of the
// transaction; scope puts it back.
func unscope(ctx context.Context, tx *sql.Tx) error {
	tables, err := scopedTables(ctx, tx)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+pq.QuoteIdentifier(table)+` NO FORCE ROW LEVEL SECURITY`); err != nil {
			return fmt.Errorf("migrating %s: %w", table, err)
		}
	}
	return nil
}
