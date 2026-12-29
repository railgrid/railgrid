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
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lib/pq"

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

	// Static lint accepts valid scoped tables, temp tables, partitions,
	// block-commented DDL, and explicitly opted-out tables.
	for name, files := range map[string]fstest.MapFS{
		"quoted workspace column": {
			"0001_ok.sql": {Data: []byte(`CREATE TABLE items ("workspace" text NOT NULL, id int);`)},
		},
		"workspace and workspace_id": {
			"0001_ok.sql": {Data: []byte(`CREATE TABLE slack_events (workspace text NOT NULL, workspace_id text NOT NULL, id int);`)},
		},
		"temp table": {
			"0001_ok.sql": {Data: []byte(`CREATE TEMP TABLE scratch (id int); CREATE TEMPORARY TABLE scratch2 (id int);`)},
		},
		"partition child": {
			"0001_ok.sql": {Data: []byte(`CREATE TABLE events (workspace text NOT NULL, ts date NOT NULL) PARTITION BY RANGE (ts); CREATE TABLE events_2026 PARTITION OF events FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');`)},
		},
		"block comment ignored": {
			"0001_ok.sql": {Data: []byte(`/* CREATE TABLE ghost (id int); /* nested CREATE TABLE ghost2 (id int); */ */ SELECT 1;`)},
		},
		"directive opt-out": {
			"0001_ok.sql": {Data: []byte("-- railgrid:unscoped share_index -- opaque token lookup\nCREATE TABLE share_index (token_hash text PRIMARY KEY, target_workspace text NOT NULL);")},
		},
		"directive opt-out schema qualified": {
			"0001_ok.sql": {Data: []byte("-- railgrid:unscoped public.share_index\nCREATE TABLE public.share_index (token_hash text PRIMARY KEY);")},
		},
		"directive opt-out public schema matches unqualified table": {
			"0001_ok.sql": {Data: []byte("-- railgrid:unscoped public.share_index\nCREATE TABLE share_index (token_hash text PRIMARY KEY);")},
		},
		"directive opt-out unqualified matches qualified": {
			"0001_ok.sql": {Data: []byte("-- railgrid:unscoped share_index\nCREATE TABLE public.share_index (token_hash text PRIMARY KEY);")},
		},
		"table using LIKE clause deferred to runtime": {
			"0001_ok.sql": {Data: []byte(`CREATE TABLE parent (workspace text NOT NULL, id int); CREATE TABLE copy (LIKE parent INCLUDING ALL);`)},
		},
		"table using LIKE clause with extra columns deferred to runtime": {
			"0001_ok.sql": {Data: []byte(`CREATE TABLE parent (workspace text NOT NULL, id int); CREATE TABLE copy (extra text, LIKE parent);`)},
		},
		"table using INHERITS deferred to runtime": {
			"0001_ok.sql": {Data: []byte(`CREATE TABLE parent (workspace text NOT NULL, id int); CREATE TABLE child () INHERITS (parent);`)},
		},
		"table using INHERITS with extra columns deferred to runtime": {
			"0001_ok.sql": {Data: []byte(`CREATE TABLE parent (workspace text NOT NULL, id int); CREATE TABLE child (extra text) INHERITS (parent);`)},
		},
		"directive opt-out quoted mixed case": {
			"0001_ok.sql": {Data: []byte("-- railgrid:unscoped \"ShareIndex\"\nCREATE TABLE \"ShareIndex\" (token_hash text PRIMARY KEY);")},
		},
		"directive opt-out with workspace_id": {
			"0001_ok.sql": {Data: []byte("-- railgrid:unscoped legacy\nCREATE TABLE legacy (workspace_id text NOT NULL);")},
		},
		"directive opt-out in separate migration": {
			"0001_ok.sql": {Data: []byte("-- railgrid:unscoped share_index\nSELECT 1;")},
			"0002_ok.sql": {Data: []byte("CREATE TABLE share_index (token_hash text PRIMARY KEY);")},
		},
		"CREATE workspace_id then ALTER RENAME TO workspace": {
			"0001_create.sql": {Data: []byte("CREATE TABLE items (workspace_id text NOT NULL, id int);")},
			"0002_rename.sql": {Data: []byte("ALTER TABLE items RENAME COLUMN workspace_id TO workspace;")},
		},
		"CREATE missing workspace then ALTER ADD COLUMN workspace": {
			"0001_create.sql": {Data: []byte("CREATE TABLE items (id int);")},
			"0002_add.sql":    {Data: []byte("ALTER TABLE items ADD COLUMN workspace text NOT NULL;")},
		},
		"CREATE missing workspace then DROP TABLE": {
			"0001_create.sql": {Data: []byte("CREATE TABLE temp_legacy (id int);")},
			"0002_drop.sql":   {Data: []byte("DROP TABLE IF EXISTS temp_legacy;")},
		},
		"CREATE missing workspace then RENAME TABLE and ADD workspace": {
			"0001_create.sql": {Data: []byte("CREATE TABLE old_items (id int);")},
			"0002_rename.sql": {Data: []byte("ALTER TABLE old_items RENAME TO items;")},
			"0003_add.sql":    {Data: []byte("ALTER TABLE public.items ADD workspace text NOT NULL;")},
		},
	} {
		if err := database.CheckMigrations(files); err != nil {
			t.Errorf("valid case %s: unexpected error: %v", name, err)
		}
	}

	// Static lint rejects tables missing workspace (or using workspace_id
	// instead), including tricky SQL forms.
	for _, tc := range []struct {
		name string
		sql  string
		want []string
	}{
		{
			name: "missing workspace",
			sql:  `CREATE TABLE entries (id int, body text);`,
			want: []string{"entries", "workspace", "railgrid:unscoped entries"},
		},
		{
			name: "if not exists missing workspace",
			sql:  `CREATE TABLE IF NOT EXISTS entries (id int);`,
			want: []string{"entries", "workspace"},
		},
		{
			name: "unlogged missing workspace",
			sql:  `CREATE UNLOGGED TABLE cache (k text PRIMARY KEY, v text);`,
			want: []string{"cache", "workspace"},
		},
		{
			name: "workspace_id hint",
			sql:  `CREATE TABLE entries (workspace_id text NOT NULL, id int);`,
			want: []string{"entries", "workspace_id", "workspace"},
		},
		{
			name: "quoted workspace_id hint",
			sql:  `CREATE TABLE entries ("workspace_id" text NOT NULL, id int);`,
			want: []string{"entries", "workspace_id", "workspace"},
		},
		{
			name: "target_workspace is not workspace",
			sql:  `CREATE TABLE share_index (token_hash text PRIMARY KEY, target_workspace text NOT NULL);`,
			want: []string{"share_index", "workspace", "railgrid:unscoped share_index"},
		},
		{
			name: "workspace only in constraint",
			sql:  `CREATE TABLE bad (id int, CONSTRAINT workspace CHECK (id > 0), PRIMARY KEY (id));`,
			want: []string{"bad", "workspace"},
		},
		{
			name: "workspace only in check literal",
			sql:  `CREATE TABLE bad (id int, kind text CHECK (kind <> 'workspace'));`,
			want: []string{"bad", "workspace"},
		},
		{
			name: "second table in same file missing workspace",
			sql:  `CREATE TABLE good (workspace text NOT NULL, id int); CREATE TABLE bad (id int);`,
			want: []string{"bad", "workspace"},
		},
		{
			name: "directive names wrong table",
			sql:  "-- railgrid:unscoped other\nCREATE TABLE entries (id int);",
			want: []string{"entries", "workspace"},
		},
		{
			name: "directive wrong schema",
			sql:  "-- railgrid:unscoped other.entries\nCREATE TABLE public.entries (id int);",
			want: []string{"public.entries", "workspace"},
		},
		{
			name: "directive non-public schema does not match unqualified table",
			sql:  "-- railgrid:unscoped other.entries\nCREATE TABLE entries (id int);",
			want: []string{"entries", "workspace"},
		},
		{
			name: "quoted column named like is not a LIKE clause",
			sql:  `CREATE TABLE entries ("like" text);`,
			want: []string{"entries", "workspace"},
		},
		{
			name: "bad table after LIKE table is still rejected",
			sql:  `CREATE TABLE parent (workspace text NOT NULL, id int); CREATE TABLE copy (LIKE parent); CREATE TABLE bad (id int);`,
			want: []string{"bad", "workspace"},
		},
		{
			name: "bad table after INHERITS table is still rejected",
			sql:  `CREATE TABLE parent (workspace text NOT NULL, id int); CREATE TABLE child () INHERITS (parent); CREATE TABLE bad (id int);`,
			want: []string{"bad", "workspace"},
		},
		{
			name: "unterminated double-quoted identifier in directive",
			sql:  "-- railgrid:unscoped \"share_index\nCREATE TABLE share_index (id int);",
			want: []string{"invalid railgrid:unscoped", "unterminated double-quoted identifier"},
		},
		{
			name: "unterminated double-quoted identifier in SQL",
			sql:  `CREATE TABLE "entries (workspace text NOT NULL, id int);`,
			want: []string{"unterminated double-quoted identifier"},
		},
		{
			name: "directive wrong case for quoted table",
			sql:  "-- railgrid:unscoped shareindex\nCREATE TABLE \"ShareIndex\" (id int);",
			want: []string{"ShareIndex", "workspace"},
		},
		{
			name: "directive inside string literal ignored",
			sql:  `SELECT '-- railgrid:unscoped entries'; CREATE TABLE entries (id int);`,
			want: []string{"entries", "workspace"},
		},
		{
			name: "directive inside dollar quote ignored",
			sql:  "SELECT $$\n-- railgrid:unscoped entries\n$$; CREATE TABLE entries (id int);",
			want: []string{"entries", "workspace"},
		},
		{
			name: "directive inside escape string ignored",
			sql:  `SELECT E'it\'s\n-- railgrid:unscoped entries'; CREATE TABLE entries (id int);`,
			want: []string{"entries", "workspace"},
		},
		{
			name: "empty directive",
			sql:  "-- railgrid:unscoped\nCREATE TABLE entries (workspace text NOT NULL, id int);",
			want: []string{"railgrid:unscoped", "table name"},
		},
		{
			name: "directive with trailing punctuation",
			sql:  "-- railgrid:unscoped entries, other\nCREATE TABLE entries (workspace text NOT NULL, id int);",
			want: []string{"invalid railgrid:unscoped"},
		},
		{
			name: "directive with space-separated extra token",
			sql:  "-- railgrid:unscoped entries other\nCREATE TABLE entries (workspace text NOT NULL, id int);",
			want: []string{"invalid railgrid:unscoped", "other"},
		},
		{
			name: "directive with empty quoted table name",
			sql:  "-- railgrid:unscoped \"\"\nCREATE TABLE entries (workspace text NOT NULL, id int);",
			want: []string{"invalid railgrid:unscoped"},
		},
		{
			name: "typo directive missing space",
			sql:  "--railgrid:unscopedlookup\nCREATE TABLE lookup (id int);",
			want: []string{"unknown or malformed railgrid directive"},
		},
		{
			name: "typo directive colon separator",
			sql:  "-- railgrid:unscoped:lookup\nCREATE TABLE lookup (id int);",
			want: []string{"unknown or malformed railgrid directive"},
		},
		{
			name: "unknown railgrid directive",
			sql:  "-- railgrid:ignore lookup\nCREATE TABLE lookup (id int);",
			want: []string{"unknown or malformed railgrid directive"},
		},
		{
			name: "CREATE workspace then ALTER DROP COLUMN workspace",
			sql:  "CREATE TABLE entries (workspace text NOT NULL, id int); ALTER TABLE entries DROP COLUMN workspace;",
			want: []string{"entries", "workspace"},
		},
		{
			name: "CREATE workspace then ALTER RENAME TO workspace_id",
			sql:  "CREATE TABLE entries (workspace text NOT NULL, id int); ALTER TABLE entries RENAME COLUMN workspace TO workspace_id;",
			want: []string{"entries", "workspace_id", "workspace"},
		},
		{
			name: "directive with empty quoted table in qualified name",
			sql:  "-- railgrid:unscoped public.\"\"\nCREATE TABLE entries (workspace text NOT NULL, id int);",
			want: []string{"invalid railgrid:unscoped"},
		},
		{
			name: "directive with empty quoted schema in qualified name",
			sql:  "-- railgrid:unscoped \"\".entries\nCREATE TABLE entries (workspace text NOT NULL, id int);",
			want: []string{"invalid railgrid:unscoped"},
		},
	} {
		err := database.CheckMigrations(fstest.MapFS{"0001_test.sql": {Data: []byte(tc.sql)}})
		if err == nil {
			t.Errorf("%s: accepted", tc.name)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: err = %q, want it to contain %q", tc.name, err.Error(), w)
			}
		}
	}

	// CheckMigrations accepts WithUnscopedTables options and validates them.
	unscopedFS := fstest.MapFS{
		"0001_share.sql": {Data: []byte(`CREATE TABLE share_index (token_hash text PRIMARY KEY, target_workspace text NOT NULL);`)},
	}
	if err := database.CheckMigrations(unscopedFS); err == nil {
		t.Errorf("CheckMigrations without WithUnscopedTables accepted unscoped table")
	}
	if err := database.CheckMigrations(unscopedFS, database.WithUnscopedTables("share_index")); err != nil {
		t.Errorf("CheckMigrations with WithUnscopedTables(share_index): %v", err)
	}
	if err := database.CheckMigrations(unscopedFS, database.WithUnscopedTables("public.share_index")); err != nil {
		t.Errorf("CheckMigrations with WithUnscopedTables(public.share_index): %v", err)
	}
	if err := database.CheckMigrations(unscopedFS, database.WithUnscopedTables("other.share_index")); err == nil {
		t.Errorf("CheckMigrations with WithUnscopedTables(other.share_index) accepted unqualified table")
	}
	for _, badOpt := range []string{"", "   ", "\t\n", "share_index -- comment", "share_index /* comment */", "/* comment */ share_index", `"share_index`, `""`, `public.""`} {
		if err := database.CheckMigrations(notes, database.WithUnscopedTables(badOpt)); err == nil || !strings.Contains(err.Error(), "invalid unscoped table name") {
			t.Errorf("CheckMigrations with invalid WithUnscopedTables(%q): err = %v, want invalid unscoped table name", badOpt, err)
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
	counted := withMigration("0002_count.sql", "-- railgrid:unscoped applied\nCREATE TABLE IF NOT EXISTS applied (n int); INSERT INTO applied VALUES (1);")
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

// A development sandbox's database is disposable: migrations that diverged
// from what was applied (an edited one, one renamed or deleted) rebuild the
// schema from the first instead of refusing it. An ordinary database still
// refuses an edit and serves on without a migration it has and the binary
// has not.
func TestADisposableDatabaseIsRebuilt(t *testing.T) {
	// The template's migration, applied when the sandbox first started.
	template := fstest.MapFS{"0001_create_shifts.sql": {Data: []byte(`CREATE TABLE shifts (workspace text NOT NULL, who text NOT NULL);
		CREATE TYPE shift_kind AS ENUM ('day', 'night');`)}}
	for name, url := range map[string]func(t *testing.T) string{
		"as the schema's owner": func(t *testing.T) string { return databasetest.URL(t) },
		// The add-on's own role, which owns its database (in the test, may
		// create a schema in it) and is no superuser.
		"as the add-on's role": func(t *testing.T) string {
			url := databasetest.URLAs(t, "addon")
			grantCreate(t, url)
			return url
		},
	} {
		t.Run(name, func(t *testing.T) {
			url := url(t)
			ctx := t.Context()
			db, err := database.Open(ctx, database.Options{URL: url, Migrations: template})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Workspace("team-a").Exec(ctx, `INSERT INTO shifts (workspace, who) VALUES ($1, 'ann')`); err != nil {
				t.Fatal(err)
			}
			_ = db.Close()

			// The author rewrote 0001: an ordinary database refuses it...
			articles := fstest.MapFS{"0001_create_articles.sql": {Data: []byte(`CREATE TABLE articles (workspace text NOT NULL, title text NOT NULL);
				CREATE TYPE shift_kind AS ENUM ('other');`)}}
			if _, err := database.Open(ctx, database.Options{URL: url, Migrations: articles}); err == nil || !strings.Contains(err.Error(), "was changed after it was applied") {
				t.Fatalf("an ordinary database with an edited migration: %v", err)
			}
			// ...a disposable one starts over: the template's table and type
			// are gone, the new migration applied, and the table scoped.
			db, err = database.Open(ctx, database.Options{URL: url, Migrations: articles, Disposable: true})
			if err != nil {
				t.Fatalf("a disposable database with an edited migration: %v", err)
			}
			if _, err := db.Workspace("team-a").Exec(ctx, `INSERT INTO articles (workspace, title) VALUES ($1, 'news')`); err != nil {
				t.Fatal(err)
			}
			_ = db.Close()
			raw := rawDB(t, url)
			var shifts sql.NullString
			if err := raw.QueryRow(`SELECT to_regclass('shifts')::text`).Scan(&shifts); err != nil || shifts.Valid {
				t.Fatalf("the template's table after the rebuild: %v %v", shifts, err)
			}
			var recorded []string
			rows, err := raw.Query(`SELECT name FROM railgrid_migrations ORDER BY version`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var n string
				if err := rows.Scan(&n); err != nil {
					t.Fatal(err)
				}
				recorded = append(recorded, n)
			}
			_ = rows.Close()
			if strings.Join(recorded, ",") != "0001_create_articles" {
				t.Fatalf("recorded migrations after the rebuild: %v", recorded)
			}

			// A migration deleted: an ordinary database serves on (a newer
			// binary's), a disposable one is rebuilt without it.
			withSources := fstest.MapFS{
				"0001_create_articles.sql": articles["0001_create_articles.sql"],
				"0002_create_sources.sql":  {Data: []byte(`CREATE TABLE sources (workspace text NOT NULL, url text NOT NULL);`)},
			}
			for _, step := range []struct {
				files      fstest.MapFS
				disposable bool
				sources    bool
			}{
				{withSources, true, true},
				{articles, false, true},
				{articles, true, false},
			} {
				db, err := database.Open(ctx, database.Options{URL: url, Migrations: step.files, Disposable: step.disposable})
				if err != nil {
					t.Fatalf("%d migrations, disposable %v: %v", len(step.files), step.disposable, err)
				}
				_ = db.Close()
				var sources sql.NullString
				if err := raw.QueryRow(`SELECT to_regclass('sources')::text`).Scan(&sources); err != nil || sources.Valid != step.sources {
					t.Fatalf("%d migrations, disposable %v: sources exists %v, want %v (%v)", len(step.files), step.disposable, sources.Valid, step.sources, err)
				}
			}
		})
	}
}

// grantCreate lets the role of url create schemas in its database, as the
// add-on's role, which owns its database, may.
func grantCreate(t *testing.T, url string) {
	t.Helper()
	admin := rawDB(t, os.Getenv(databasetest.EnvURL))
	var role string
	if err := rawDB(t, url).QueryRow(`SELECT current_user`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := admin.QueryRow(`SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(`GRANT CREATE ON DATABASE ` + pq.QuoteIdentifier(name) + ` TO ` + pq.QuoteIdentifier(role)); err != nil {
		t.Fatal(err)
	}
	// Before the role is dropped: cleanups run last first.
	t.Cleanup(func() {
		if _, err := admin.Exec(`REVOKE CREATE ON DATABASE ` + pq.QuoteIdentifier(name) + ` FROM ` + pq.QuoteIdentifier(role)); err != nil {
			t.Errorf("revoking CREATE from %s: %v", role, err)
		}
	})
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

func TestResolveWorkspaceRejectsInvalidIdentifiersAndEmptyKey(t *testing.T) {
	db := database.New(database.Options{Migrations: notes})
	if _, err := db.ResolveWorkspace(t.Context(), "bad-table", "k", "w", "abc"); err == nil {
		t.Fatal("expected invalid table identifier to be rejected")
	}
	if _, err := db.ResolveWorkspace(t.Context(), "share_index", "k;drop", "w", "abc"); err == nil {
		t.Fatal("expected invalid key column identifier to be rejected")
	}
	if _, err := db.ResolveWorkspace(t.Context(), "share_index", "k", database.WorkspaceColumn, "abc"); err == nil {
		t.Fatalf("expected %q workspace column to be rejected", database.WorkspaceColumn)
	}
	if _, err := db.ResolveWorkspace(t.Context(), "share_index", "k", "w", "   "); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("empty key err = %v, want sql.ErrNoRows", err)
	}
}

func TestResolveWorkspaceRoundTripAndForget(t *testing.T) {
	migrations := fstest.MapFS{
		"0001_create_shares.sql": {Data: []byte(`
CREATE TABLE shares (
	workspace text NOT NULL,
	token_hash text NOT NULL,
	PRIMARY KEY (workspace, token_hash)
);

-- railgrid:unscoped share_index
CREATE TABLE share_index (
	token_hash text PRIMARY KEY,
	target_workspace text NOT NULL
);

CREATE FUNCTION sync_share_index() RETURNS trigger AS $$
BEGIN
	IF TG_OP = 'DELETE' THEN
		DELETE FROM share_index WHERE token_hash = OLD.token_hash;
		RETURN OLD;
	END IF;
	IF TG_OP = 'UPDATE' AND OLD.token_hash IS DISTINCT FROM NEW.token_hash THEN
		DELETE FROM share_index WHERE token_hash = OLD.token_hash;
	END IF;
	INSERT INTO share_index (token_hash, target_workspace)
	VALUES (NEW.token_hash, NEW.workspace)
	ON CONFLICT (token_hash) DO UPDATE SET target_workspace = EXCLUDED.target_workspace;
	RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_share_index
	AFTER INSERT OR UPDATE OR DELETE ON shares
	FOR EACH ROW EXECUTE FUNCTION sync_share_index();
`)},
	}

	if err := database.CheckMigrations(migrations); err != nil {
		t.Fatalf("CheckMigrations: %v", err)
	}

	url := databasetest.URLAs(t, "addon")
	ctx := t.Context()
	db, err := database.Open(ctx, database.Options{URL: url, Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.Workspace("team-a").Exec(ctx, `INSERT INTO shares (workspace, token_hash) VALUES ($1, $2)`, "hash-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Workspace("team-b").Exec(ctx, `INSERT INTO shares (workspace, token_hash) VALUES ($1, $2)`, "hash-b"); err != nil {
		t.Fatal(err)
	}

	if got, err := db.ResolveWorkspace(ctx, "share_index", "token_hash", "target_workspace", "hash-a"); err != nil || got != "team-a" {
		t.Fatalf("ResolveWorkspace(hash-a) = %q, %v; want team-a, nil", got, err)
	}
	if got, err := db.ResolveWorkspace(ctx, "share_index", "token_hash", "target_workspace", "hash-b"); err != nil || got != "team-b" {
		t.Fatalf("ResolveWorkspace(hash-b) = %q, %v; want team-b, nil", got, err)
	}
	if _, err := db.ResolveWorkspace(ctx, "share_index", "token_hash", "target_workspace", "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ResolveWorkspace(missing) err = %v, want sql.ErrNoRows", err)
	}
	if _, err := db.ResolveWorkspace(ctx, "shares", "token_hash", database.WorkspaceColumn, "hash-a"); err == nil {
		t.Fatalf("expected ResolveWorkspace on RLS-scoped column %q to return an error", database.WorkspaceColumn)
	}

	if err := db.Workspace("team-a").Forget(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveWorkspace(ctx, "share_index", "token_hash", "target_workspace", "hash-a"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ResolveWorkspace(hash-a) after Forget err = %v, want sql.ErrNoRows", err)
	}
	if got, err := db.ResolveWorkspace(ctx, "share_index", "token_hash", "target_workspace", "hash-b"); err != nil || got != "team-b" {
		t.Fatalf("ResolveWorkspace(hash-b) after team-a Forget = %q, %v; want team-b, nil", got, err)
	}
}

func TestMigrationEnforcesWorkspaceColumnAndOptOuts(t *testing.T) {
	ctx := t.Context()

	t.Run("rejects table without workspace and rolls back", func(t *testing.T) {
		url := databasetest.URLAs(t, "addon")
		bad := withMigration("0002_orphan.sql", `CREATE TABLE orphan (id int PRIMARY KEY);`)
		_, err := database.Open(ctx, database.Options{URL: url, Migrations: bad})
		if err == nil {
			t.Fatal("expected migration creating table without workspace column to fail")
		}
		for _, want := range []string{"orphan", "workspace", "railgrid:unscoped orphan", "WithUnscopedTables"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %q, want it to contain %q", err.Error(), want)
			}
		}
		var exists sql.NullString
		if qerr := rawDB(t, url).QueryRow(`SELECT to_regclass('orphan')::text`).Scan(&exists); qerr != nil || exists.Valid {
			t.Fatalf("orphan table after failed migration: exists=%v err=%v", exists, qerr)
		}
	})

	t.Run("hints workspace_id rename at runtime", func(t *testing.T) {
		url := databasetest.URLAs(t, "addon")
		bad := withMigration("0002_bad_col.sql", `CREATE TABLE bad_col (workspace_id text NOT NULL, id int);`)
		_, err := database.Open(ctx, database.Options{URL: url, Migrations: bad})
		if err == nil || !strings.Contains(err.Error(), "workspace_id") || !strings.Contains(err.Error(), "workspace") {
			t.Fatalf("err = %v, want workspace_id -> workspace hint", err)
		}
	})

	t.Run("catches CTAS table without workspace at runtime", func(t *testing.T) {
		url := databasetest.URLAs(t, "addon")
		bad := withMigration("0002_ctas.sql", `CREATE TABLE derived AS SELECT 1 AS id;`)
		_, err := database.Open(ctx, database.Options{URL: url, Migrations: bad})
		if err == nil || !strings.Contains(err.Error(), "derived") || !strings.Contains(err.Error(), "workspace") {
			t.Fatalf("err = %v, want derived missing workspace error", err)
		}
	})

	t.Run("opt-out via SQL directive persists across restart", func(t *testing.T) {
		url := databasetest.URLAs(t, "addon")
		files := withMigration("0002_lookup.sql", "-- railgrid:unscoped lookup_index\nCREATE TABLE lookup_index (token_hash text PRIMARY KEY, target_workspace text NOT NULL);")
		if err := database.CheckMigrations(files); err != nil {
			t.Fatalf("CheckMigrations: %v", err)
		}
		db, err := database.Open(ctx, database.Options{URL: url, Migrations: files})
		if err != nil {
			t.Fatalf("first Open: %v", err)
		}
		_ = db.Close()
		// Reopen with no pending migrations: directive from 0002 still applies.
		db, err = database.Open(ctx, database.Options{URL: url, Migrations: files})
		if err != nil {
			t.Fatalf("second Open: %v", err)
		}
		_ = db.Close()
	})

	t.Run("opt-out via WithUnscopedTables option", func(t *testing.T) {
		url := databasetest.URLAs(t, "addon")
		files := withMigration("0002_lookup.sql", `CREATE TABLE lookup_index (token_hash text PRIMARY KEY, target_workspace text NOT NULL);`)
		// Opting out a different table does not bypass the guard.
		if _, err := database.Open(ctx, database.Options{URL: url, Migrations: files}, database.WithUnscopedTables("other_table")); err == nil || !strings.Contains(err.Error(), "lookup_index") {
			t.Fatalf("wrong opt-out: %v", err)
		}
		// Opting out lookup_index succeeds.
		db, err := database.Open(ctx, database.Options{URL: url, Migrations: files}, database.WithUnscopedTables("lookup_index"))
		if err != nil {
			t.Fatalf("Open with WithUnscopedTables: %v", err)
		}
		_ = db.Close()
		// Reopening without the opt-out fails.
		if _, err := database.Open(ctx, database.Options{URL: url, Migrations: files}); err == nil || !strings.Contains(err.Error(), "lookup_index") {
			t.Fatalf("reopen without WithUnscopedTables: %v", err)
		}
		// Reopening with Options.UnscopedTables also succeeds.
		db, err = database.Open(ctx, database.Options{URL: url, Migrations: files, UnscopedTables: []string{"lookup_index"}})
		if err != nil {
			t.Fatalf("Open with Options.UnscopedTables: %v", err)
		}
		_ = db.Close()
	})

	t.Run("invalid WithUnscopedTables name is rejected", func(t *testing.T) {
		for _, badName := range []string{"", "   ", "\t\n", "bad;drop", `""`, `public.""`, `"".entries`, `"share_index`, "foo -- bar", "foo /* bar */", "/* bar */ foo"} {
			db := database.New(database.Options{Migrations: notes}, database.WithUnscopedTables(badName))
			if err := db.Check(); err == nil {
				t.Fatalf("%q: expected db not ready", badName)
			}
			db.Start(ctx)
			if err := db.Check(); err == nil || !strings.Contains(err.Error(), "invalid unscoped table name") {
				t.Fatalf("%q: Check = %v, want invalid unscoped table name", badName, err)
			}
		}
	})

	t.Run("LIKE and INHERITS tables are enforced at runtime via pg_attribute", func(t *testing.T) {
		url := databasetest.URLAs(t, "addon")
		good := withMigration("0002_inherit.sql", `
			CREATE TABLE notes_copy (LIKE notes INCLUDING ALL);
			CREATE TABLE notes_child (extra text) INHERITS (notes);
		`)
		if err := database.CheckMigrations(good); err != nil {
			t.Fatalf("CheckMigrations(good LIKE/INHERITS): %v", err)
		}
		db, err := database.Open(ctx, database.Options{URL: url, Migrations: good})
		if err != nil {
			t.Fatalf("Open(good LIKE/INHERITS): %v", err)
		}
		_ = db.Close()

		badURL := databasetest.URLAs(t, "addon")
		bad := withMigration("0002_bad_like.sql", `
			-- railgrid:unscoped orphan_parent
			CREATE TABLE orphan_parent (id int PRIMARY KEY);
			CREATE TABLE orphan_copy (LIKE orphan_parent INCLUDING ALL);
		`)
		if err := database.CheckMigrations(bad); err != nil {
			t.Fatalf("CheckMigrations(bad LIKE deferred to runtime): %v", err)
		}
		if _, err := database.Open(ctx, database.Options{URL: badURL, Migrations: bad}); err == nil || !strings.Contains(err.Error(), "orphan_copy") {
			t.Fatalf("Open(bad LIKE): err = %v, want orphan_copy missing workspace error", err)
		}
	})

	t.Run("WithUnscopedTables does not disable RLS on table with workspace column", func(t *testing.T) {
		url := databasetest.URLAs(t, "addon")
		db, err := database.Open(ctx, database.Options{URL: url, Migrations: notes}, database.WithUnscopedTables("notes"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		for _, ws := range []string{"team-a", "team-b"} {
			if _, err := db.Workspace(ws).Exec(ctx, `INSERT INTO notes (workspace, body) VALUES ($1, $2)`, "of "+ws); err != nil {
				t.Fatal(err)
			}
		}
		if got := scan(t, db.Workspace("team-a"), `SELECT body FROM notes WHERE $1::text IS NOT NULL ORDER BY body`); strings.Join(got, ",") != "of team-a" {
			t.Fatalf("team-a reads %v, want only its own row (RLS must remain forced)", got)
		}
	})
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
