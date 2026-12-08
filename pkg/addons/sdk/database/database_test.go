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

package database_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database/databasetest"
)

var notes = fstest.MapFS{
	"0001_create_notes.sql": {Data: []byte(`CREATE TABLE notes (
		workspace text NOT NULL,
		id bigserial,
		body text NOT NULL,
		PRIMARY KEY (workspace, id)
	);`)},
}

func withMigration(name, sql string) fstest.MapFS {
	out := fstest.MapFS{}
	for k, v := range notes {
		out[k] = v
	}
	out[name] = &fstest.MapFile{Data: []byte(sql)}
	return out
}

func TestCheckMigrations(t *testing.T) {
	if err := database.CheckMigrations(notes); err != nil {
		t.Fatalf("good migrations: %v", err)
	}
	for name, files := range map[string]fstest.MapFS{
		"no version":      {"create_notes.sql": {Data: []byte("SELECT 1")}},
		"not .sql":        {"0001_create_notes.up": {Data: []byte("SELECT 1")}},
		"capitals":        {"0001_Create.sql": {Data: []byte("SELECT 1")}},
		"version zero":    {"0_create.sql": {Data: []byte("SELECT 1")}},
		"empty":           {"0001_create.sql": {Data: []byte("  \n")}},
		"a version twice": {"0001_a.sql": {Data: []byte("SELECT 1")}, "001_b.sql": {Data: []byte("SELECT 1")}},
	} {
		if err := database.CheckMigrations(files); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Without a database the add-on is not ready, and says what to set.
func TestStartWithoutADatabase(t *testing.T) {
	t.Setenv(database.EnvURL, "")
	db := database.New(database.Options{Migrations: notes})
	if err := db.Check(); err == nil {
		t.Fatal("ready before it started")
	}
	db.Start(t.Context())
	err := db.Check()
	if err == nil || !strings.Contains(err.Error(), database.EnvURL) {
		t.Fatalf("Check = %v, want it to name %s", err, database.EnvURL)
	}
	if _, err := db.Workspace("team1").Exec(t.Context(), `INSERT INTO notes (workspace, body) VALUES ($1, 'x')`); !errors.Is(err, database.ErrNotReady) {
		t.Fatalf("a statement before the database is ready: %v, want ErrNotReady", err)
	}
}

// Start reaches the database in the background; the add-on is ready once it
// has migrated it.
func TestStart(t *testing.T) {
	t.Setenv(database.EnvURL, databasetest.URL(t))
	db := database.New(database.Options{Migrations: notes})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db.Start(ctx)
	deadline := time.Now().Add(20 * time.Second)
	for db.Check() != nil {
		if time.Now().After(deadline) {
			t.Fatalf("not ready: %v", db.Check())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := db.Workspace("team1").Exec(ctx, `INSERT INTO notes (workspace, body) VALUES ($1, 'x')`); err != nil {
		t.Fatal(err)
	}
}

// Replicas starting together apply each migration once: the advisory lock
// serializes them, and the later ones find it applied.
func TestMigrationsApplyOnceUnderALock(t *testing.T) {
	url := databasetest.URL(t)
	counted := withMigration("0002_count.sql", `CREATE TABLE IF NOT EXISTS applied (n int); INSERT INTO applied VALUES (1);`)
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			db, err := database.Open(t.Context(), database.Options{URL: url, Migrations: counted})
			if err != nil {
				errs <- err
				return
			}
			_ = db.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	raw := rawDB(t, url)
	var applied, recorded int
	if err := raw.QueryRow(`SELECT count(*) FROM applied`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow(`SELECT count(*) FROM railgrid_migrations`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if applied != 1 || recorded != 2 {
		t.Fatalf("the migration ran %d times and %d are recorded, want once and 2", applied, recorded)
	}
}

// An applied migration is never edited: the add-on refuses to start, and
// says which.
func TestAnEditedMigrationIsRefused(t *testing.T) {
	url := databasetest.URL(t)
	db, err := database.Open(t.Context(), database.Options{URL: url, Migrations: notes})
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	edited := fstest.MapFS{"0001_create_notes.sql": {Data: []byte(`CREATE TABLE notes (workspace text NOT NULL, body text);`)}}
	_, err = database.Open(t.Context(), database.Options{URL: url, Migrations: edited})
	if err == nil || !strings.Contains(err.Error(), "0001_create_notes was changed after it was applied") {
		t.Fatalf("an edited migration: %v", err)
	}
	// A failing migration leaves nothing behind.
	broken := withMigration("0002_broken.sql", `CREATE TABLE half (n int); SELECT no_such_function();`)
	if _, err := database.Open(t.Context(), database.Options{URL: url, Migrations: broken}); err == nil || !strings.Contains(err.Error(), "0002_broken") {
		t.Fatalf("a failing migration: %v", err)
	}
	var half sql.NullString
	if err := rawDB(t, url).QueryRow(`SELECT to_regclass('half')::text`).Scan(&half); err != nil || half.Valid {
		t.Fatalf("the failed migration's table: %v %v", half, err)
	}
}

// A statement through a workspace sees that workspace's rows, and one that
// does not use $1 is refused before it is sent.
func TestAWorkspaceSeesItsOwnRows(t *testing.T) {
	db := databasetest.Open(t, notes)
	ctx := t.Context()
	a, b := db.Workspace("team-a"), db.Workspace("team-b")
	for ws, body := range map[database.Workspace]string{a: "of a", b: "of b"} {
		if _, err := ws.Exec(ctx, `INSERT INTO notes (workspace, body) VALUES ($1, $2)`, body); err != nil {
			t.Fatal(err)
		}
	}
	if got := bodies(t, a); strings.Join(got, ",") != "of a" {
		t.Fatalf("team-a reads %v", got)
	}
	var body string
	if err := b.QueryRow(ctx, `SELECT body FROM notes WHERE workspace = $1`).Scan(&body); err != nil || body != "of b" {
		t.Fatalf("team-b reads %q, %v", body, err)
	}
	if err := b.QueryRow(ctx, `SELECT body FROM notes WHERE workspace = $1 AND body = $2`, "of a").Scan(&body); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("team-b reading a's note: %v", err)
	}
	if _, err := a.Exec(ctx, `DELETE FROM notes`); err == nil || !strings.Contains(err.Error(), "$1") {
		t.Fatalf("a statement without $1: %v", err)
	}
	if _, err := a.Query(ctx, `SELECT body FROM notes WHERE body = $2`, "x"); err == nil {
		t.Fatal("a query without $1 was sent")
	}
	if _, err := db.Workspace("root:org:team").Exec(ctx, `DELETE FROM notes WHERE workspace = $1`); err == nil {
		t.Fatal("a workspace path was taken for a logical cluster")
	}

	// Tx runs several statements in one transaction, and rolls back on an
	// error.
	err := a.Tx(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO notes (workspace, body) VALUES ($1, 'rolled back')`); err != nil {
			return err
		}
		return errors.New("changed my mind")
	})
	if err == nil || strings.Join(bodies(t, a), ",") != "of a" {
		t.Fatalf("a rolled back transaction: %v, %v", err, bodies(t, a))
	}

	if err := a.Forget(ctx); err != nil {
		t.Fatal(err)
	}
	if got := bodies(t, a); len(got) != 0 {
		t.Fatalf("team-a after Forget: %v", got)
	}
	if got := bodies(t, b); strings.Join(got, ",") != "of b" {
		t.Fatalf("team-b after team-a forgot: %v", got)
	}
}

// Row-level security keeps workspaces apart below the queries: as an add-on
// that is not a superuser, a statement that forgets to compare the workspace
// still reads and writes its own workspace's rows only. A migration that
// moves data sees every workspace's.
func TestRowLevelSecurity(t *testing.T) {
	url := databasetest.URLAs(t, "addon")
	db, err := database.Open(t.Context(), database.Options{URL: url, Migrations: notes})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, ws := range []string{"team-a", "team-b"} {
		if _, err := db.Workspace(ws).Exec(ctx, `INSERT INTO notes (workspace, body) VALUES ($1, $2)`, "of "+ws); err != nil {
			t.Fatal(err)
		}
	}
	// $1 used, the predicate not: the policy still scopes the statement.
	if got := scan(t, db.Workspace("team-a"), `SELECT body FROM notes WHERE $1::text IS NOT NULL ORDER BY body`); strings.Join(got, ",") != "of team-a" {
		t.Fatalf("an unscoped query through team-a reads %v", got)
	}
	if _, err := db.Workspace("team-a").Exec(ctx, `INSERT INTO notes (workspace, body) SELECT 'team-b', $1::text`); err == nil {
		t.Fatal("team-a wrote a row of team-b")
	}
	if _, err := db.Workspace("team-a").Exec(ctx, `UPDATE notes SET body = 'overwritten' WHERE $1::text IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if got := bodies(t, db.Workspace("team-b")); strings.Join(got, ",") != "of team-b" {
		t.Fatalf("team-b after team-a's unscoped update: %v", got)
	}
	// Outside a workspace the add-on sees nothing at all.
	var n int
	if err := rawDB(t, url).QueryRow(`SELECT count(*) FROM notes`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a statement of no workspace sees %d rows, %v", n, err)
	}
	_ = db.Close()

	// A later migration moves every workspace's data.
	moved := withMigration("0002_shout.sql", `UPDATE notes SET body = upper(body);`)
	db, err = database.Open(ctx, database.Options{URL: url, Migrations: moved})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if got := bodies(t, db.Workspace("team-b")); strings.Join(got, ",") != "OF TEAM-B" {
		t.Fatalf("team-b after the data migration: %v", got)
	}
	if got := scan(t, db.Workspace("team-b"), `SELECT body FROM notes WHERE $1::text IS NOT NULL`); strings.Join(got, ",") != "OF TEAM-B" {
		t.Fatalf("the policy after the data migration: %v", got)
	}
}

func bodies(t *testing.T, ws database.Workspace) []string {
	t.Helper()
	return scan(t, ws, `SELECT body FROM notes WHERE workspace = $1 ORDER BY body`)
}

func scan(t *testing.T, ws database.Workspace, query string) []string {
	t.Helper()
	rows, err := ws.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func rawDB(t *testing.T, url string) *sql.DB {
	t.Helper()
	raw, err := sql.Open("postgres", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return raw
}
