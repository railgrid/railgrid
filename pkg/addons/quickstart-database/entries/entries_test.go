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

package entries_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/quickstart-database/entries"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-database/migrations"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database/databasetest"
)

func TestCheckMessage(t *testing.T) {
	for message, ok := range map[string]bool{"hi": true, "  ": false, "": false, strings.Repeat("é", entries.MaxMessage): true, strings.Repeat("x", entries.MaxMessage+1): false} {
		if err := entries.CheckMessage(message); (err == nil) != ok {
			t.Errorf("CheckMessage(%.10q...) = %v", message, err)
		}
	}
}

// A book's entries: signed, read newest first a page at a time, counted,
// and deleted with the book; another book's, and another workspace's, are
// never among them.
func TestEntries(t *testing.T) {
	db := databasetest.Open(t, migrations.Files())
	ctx := t.Context()
	team, other := db.Workspace("team1"), db.Workspace("team2")

	for i := range 5 {
		if _, err := entries.Sign(ctx, team, "book-a", "alice", fmt.Sprintf("hello %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := entries.Sign(ctx, team, "book-b", "bob", "elsewhere"); err != nil {
		t.Fatal(err)
	}
	if _, err := entries.Sign(ctx, other, "book-a", "carol", "another workspace, the same uid"); err != nil {
		t.Fatal(err)
	}

	first, err := entries.List(ctx, team, "book-a", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if first.Total != 5 || len(first.Entries) != 2 || first.Entries[0].Message != "hello 4" || first.Before == 0 {
		t.Fatalf("the first page is %+v", first)
	}
	var all []string
	for page := first; ; {
		for _, e := range page.Entries {
			all = append(all, e.Message)
		}
		if page.Before == 0 {
			break
		}
		if page, err = entries.List(ctx, team, "book-a", page.Before, 2); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(all, ",") != "hello 4,hello 3,hello 2,hello 1,hello 0" {
		t.Fatalf("paging read %v", all)
	}

	counts, err := entries.Count(ctx, team, []string{"book-a", "book-b", "book-c"})
	if err != nil || counts["book-a"] != 5 || counts["book-b"] != 1 || counts["book-c"] != 0 {
		t.Fatalf("counts %v, %v", counts, err)
	}

	if err := entries.Delete(ctx, team, "book-a"); err != nil {
		t.Fatal(err)
	}
	if page, err := entries.List(ctx, team, "book-a", 0, 10); err != nil || page.Total != 0 {
		t.Fatalf("book-a after it was deleted: %+v, %v", page, err)
	}
	if page, err := entries.List(ctx, other, "book-a", 0, 10); err != nil || page.Total != 1 {
		t.Fatalf("the other workspace's book-a: %+v, %v", page, err)
	}
	if page, err := entries.List(ctx, team, "book-b", 0, 10); err != nil || page.Total != 1 {
		t.Fatalf("book-b: %+v, %v", page, err)
	}
}
