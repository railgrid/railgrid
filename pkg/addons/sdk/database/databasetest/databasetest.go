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

// Package databasetest gives a test an add-on database of its own on a real
// Postgres: a fresh schema, dropped when the test ends, so tests that run
// together never see each other's rows.
//
// The Postgres is the one EnvURL names; without it the test is skipped.
// `make run-postgres` (railgrid) or `make postgres` (an add-on made from the
// scaffold) starts one.
package databasetest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"io/fs"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
)

// EnvURL names the Postgres tests make their databases in.
const EnvURL = "RAILGRID_TEST_POSTGRES_URL"

// Open is a database of the migrations in a fresh schema, migrated, closed
// when the test ends; or the test is skipped when EnvURL is unset.
func Open(t testing.TB, migrations fs.FS) *database.DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := database.Open(ctx, database.Options{URL: URL(t), Migrations: migrations})
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// URL is the URL of a fresh schema, dropped when the test ends: what
// database.EnvURL would be for the add-on under test. Databases opened on
// it share the schema, as replicas of an add-on share its database.
func URL(t testing.TB) string {
	t.Helper()
	return URLAs(t, "")
}

// URLAs is URL for a schema owned by role, which is created as a role that
// may log in with its own name as its password and dropped with the schema:
// an add-on that is not a superuser, which row-level security applies to.
// Empty, the schema is EnvURL's user's.
func URLAs(t testing.TB, role string) string {
	t.Helper()
	base := strings.TrimSpace(os.Getenv(EnvURL))
	if base == "" {
		t.Skipf("%s is not set: this test needs a Postgres", EnvURL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatalf("%s: %v", EnvURL, err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	suffix := make([]byte, 8)
	_, _ = rand.Read(suffix)
	schema := "addon_test_" + hex.EncodeToString(suffix)
	owner := ""
	if role != "" {
		role += "_" + hex.EncodeToString(suffix)
		if _, err := admin.ExecContext(ctx, `CREATE ROLE `+pq.QuoteIdentifier(role)+` LOGIN PASSWORD `+pq.QuoteLiteral(role)); err != nil {
			t.Fatalf("creating role %s: %v", role, err)
		}
		owner = " AUTHORIZATION " + pq.QuoteIdentifier(role)
	}
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)+owner); err != nil {
		t.Fatalf("creating schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, `DROP SCHEMA `+pq.QuoteIdentifier(schema)+` CASCADE`); err != nil {
			t.Errorf("dropping schema %s: %v", schema, err)
		}
		if role != "" {
			if _, err := admin.ExecContext(ctx, `DROP ROLE `+pq.QuoteIdentifier(role)); err != nil {
				t.Errorf("dropping role %s: %v", role, err)
			}
		}
	})
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatalf("%s is not a postgres:// URL", EnvURL)
	}
	if role != "" {
		u.User = url.UserPassword(role, role)
	}
	// lib/pq passes a parameter it does not know to the server as a setting.
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}
