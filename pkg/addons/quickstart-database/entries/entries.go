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

// Package entries is every statement the guestbook add-on makes on its
// database: the signatures of a Guestbook, in the table migrations/ creates.
// Each runs through the workspace the Guestbook is in, so $1 is always that
// workspace.
package entries

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
)

// MaxMessage is the longest message, in characters, the table takes.
const MaxMessage = 500

// Entry is one signature.
type Entry struct {
	ID        int64     `json:"id"`
	Author    string    `json:"author"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"createdAt"`
}

// Page is some of a Guestbook's entries, newest first, and how many it has.
type Page struct {
	Entries []Entry `json:"entries"`
	Total   int64   `json:"total"`
	// Before reads the next, older page; zero when this is the last.
	Before int64 `json:"before,omitempty"`
}

// CheckMessage says what is wrong with a message, in words a person can act
// on, or nil.
func CheckMessage(message string) error {
	n := utf8.RuneCountInString(strings.TrimSpace(message))
	if n == 0 || n > MaxMessage {
		return fmt.Errorf("a message is 1 to %d characters", MaxMessage)
	}
	return nil
}

// Sign adds a signature to the Guestbook of uid.
func Sign(ctx context.Context, ws database.Workspace, uid, author, message string) (Entry, error) {
	if err := CheckMessage(message); err != nil {
		return Entry{}, err
	}
	entry := Entry{Author: author, Message: strings.TrimSpace(message)}
	err := ws.QueryRow(ctx, `INSERT INTO entries (workspace, guestbook_uid, author, message)
		VALUES ($1, $2, $3, $4) RETURNING id, created_at`, uid, entry.Author, entry.Message).Scan(&entry.ID, &entry.CreatedAt)
	return entry, err
}

// List reads up to limit entries of the Guestbook of uid older than before
// (all, when before is zero), newest first.
func List(ctx context.Context, ws database.Workspace, uid string, before int64, limit int) (Page, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	page := Page{Entries: []Entry{}}
	err := ws.Tx(ctx, func(tx *database.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM entries WHERE workspace = $1 AND guestbook_uid = $2`, uid).Scan(&page.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, author, message, created_at FROM entries
			WHERE workspace = $1 AND guestbook_uid = $2 AND ($3 = 0 OR id < $3)
			ORDER BY id DESC LIMIT $4`, uid, before, limit+1)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var e Entry
			if err := rows.Scan(&e.ID, &e.Author, &e.Message, &e.CreatedAt); err != nil {
				return err
			}
			page.Entries = append(page.Entries, e)
		}
		return rows.Err()
	})
	if err != nil {
		return Page{}, err
	}
	// One more than asked for says there is an older page.
	if len(page.Entries) > limit {
		page.Entries = page.Entries[:limit]
		page.Before = page.Entries[limit-1].ID
	}
	return page, nil
}

// Count is how many entries each Guestbook of uids has; one with none is
// not in the map.
func Count(ctx context.Context, ws database.Workspace, uids []string) (map[string]int64, error) {
	counts := map[string]int64{}
	if len(uids) == 0 {
		return counts, nil
	}
	rows, err := ws.Query(ctx, `SELECT guestbook_uid, count(*) FROM entries
		WHERE workspace = $1 AND guestbook_uid = ANY(string_to_array($2, ','))
		GROUP BY guestbook_uid`, strings.Join(uids, ","))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var uid string
		var n int64
		if err := rows.Scan(&uid, &n); err != nil {
			return nil, err
		}
		counts[uid] = n
	}
	return counts, rows.Err()
}

// Delete deletes every entry of the Guestbook of uid: what the reconciler
// does before it lets a deleted Guestbook go.
func Delete(ctx context.Context, ws database.Workspace, uid string) error {
	_, err := ws.Exec(ctx, `DELETE FROM entries WHERE workspace = $1 AND guestbook_uid = $2`, uid)
	return err
}
