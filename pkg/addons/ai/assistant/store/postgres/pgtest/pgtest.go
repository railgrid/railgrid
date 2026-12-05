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

// Package pgtest gives a test its own assistant store on a real Postgres.
//
// The database comes from RAILGRID_TEST_POSTGRES_URL; without it the test is
// skipped. `make run-postgres` starts one for the dev stack and
// `make test-assistant-postgres` runs the conformance suite against it.
// Every store lives in a fresh schema that is dropped when the test ends, so
// runs and parallel tests never see each other's rows.
package pgtest

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/postgres"
)

// EnvURL names the variable that holds the test database's URL.
const EnvURL = "RAILGRID_TEST_POSTGRES_URL"

// New opens a store in a fresh schema, or skips the test when no database is
// configured. The caller closes the store.
func New(t testing.TB, opts postgres.Options) *postgres.Store {
	t.Helper()
	dsn := DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := postgres.Open(ctx, dsn, opts)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return s
}

// DSN creates a fresh schema and returns a DSN that uses it, or skips the
// test when no database is configured. Stores opened on the same DSN share
// the schema, the way replicas share a database.
func DSN(t testing.TB) string {
	t.Helper()
	base := strings.TrimSpace(os.Getenv(EnvURL))
	if base == "" {
		t.Skipf("%s is not set; run `make run-postgres` and `make test-assistant-postgres` to test against Postgres", EnvURL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatalf("open %s: %v", EnvURL, err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	schema := "assistant_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatalf("create schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP SCHEMA "+pq.QuoteIdentifier(schema)+" CASCADE"); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
	})

	dsn, err := withSearchPath(base, schema)
	if err != nil {
		t.Fatalf("%s: %v", EnvURL, err)
	}
	return dsn
}

// withSearchPath points a DSN at schema. lib/pq passes unknown parameters to
// the server as run-time settings, so search_path works in both the URL and
// the key=value form.
func withSearchPath(dsn, schema string) (string, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", err
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	return fmt.Sprintf("%s search_path=%s", dsn, schema), nil
}
