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

// Package shifts is the oncall add-on's data: how a Rota's shifts are
// planned, and every statement the add-on makes on its database, in the
// table migrations/ creates. Each statement runs through the workspace the
// Rotas are in, so $1 is always that workspace.
package shifts

import (
	"context"
	"time"

	"github.com/lib/pq"

	oncallv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart-backend/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
)

// Shift is one person's turn on one Rota.
type Shift struct {
	Rota   string    `json:"rota"`
	Person string    `json:"person"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
}

// Plan is the Rota's shifts: its members in turn, from its start, one shift
// after another until its weeks are up. The same spec always plans the same
// shifts.
func Plan(rota *oncallv1alpha1.Rota) []Shift {
	hours, weeks := rota.Spec.ShiftHours, rota.Spec.Weeks
	if hours <= 0 {
		hours = 24
	}
	if weeks <= 0 {
		weeks = 4
	}
	if len(rota.Spec.Members) == 0 {
		return nil
	}
	length := time.Duration(hours) * time.Hour
	start := rota.Spec.Start.UTC()
	end := start.Add(time.Duration(weeks) * 7 * 24 * time.Hour)
	var out []Shift
	for i := 0; start.Before(end); i++ {
		next := start.Add(length)
		if next.After(end) {
			next = end
		}
		out = append(out, Shift{Rota: rota.Name, Person: rota.Spec.Members[i%len(rota.Spec.Members)].Name, Start: start, End: next})
		start = next
	}
	return out
}

// Replace makes planned the Rota of uid's shifts, in one transaction: a
// reader sees the old plan or the new one, never half of either.
func Replace(ctx context.Context, ws database.Workspace, uid string, planned []Shift) error {
	return ws.Tx(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM shifts WHERE workspace = $1 AND rota_uid = $2`, uid); err != nil {
			return err
		}
		if len(planned) == 0 {
			return nil
		}
		rotas, people := make([]string, len(planned)), make([]string, len(planned))
		starts, ends := make([]time.Time, len(planned)), make([]time.Time, len(planned))
		for i, s := range planned {
			rotas[i], people[i], starts[i], ends[i] = s.Rota, s.Person, s.Start, s.End
		}
		_, err := tx.Exec(ctx, `INSERT INTO shifts (workspace, rota_uid, rota, person, starts_at, ends_at)
			SELECT $1, $2, r, p, s, e FROM unnest($3::text[], $4::text[], $5::timestamptz[], $6::timestamptz[]) AS t(r, p, s, e)`,
			uid, pq.Array(rotas), pq.Array(people), pq.Array(starts), pq.Array(ends))
		return err
	})
}

// Delete deletes the Rota of uid's shifts: what the reconciler does before
// it lets a deleted Rota go.
func Delete(ctx context.Context, ws database.Workspace, uid string) error {
	_, err := ws.Exec(ctx, `DELETE FROM shifts WHERE workspace = $1 AND rota_uid = $2`, uid)
	return err
}

// Filter narrows Window: shifts overlapping [From, To), of one Rota and of
// one person when those are set, at most Limit of them.
type Filter struct {
	From, To     time.Time
	Rota, Person string
	Limit        int
}

// Window is the workspace's shifts that Filter lets through, earliest first.
func Window(ctx context.Context, ws database.Workspace, f Filter) ([]Shift, error) {
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 200
	}
	return query(ctx, ws, `SELECT rota, person, starts_at, ends_at FROM shifts
		WHERE workspace = $1 AND starts_at < $3 AND ends_at > $2
		  AND ($4 = '' OR rota = $4) AND ($5 = '' OR person = $5)
		ORDER BY starts_at, rota LIMIT $6`, f.From, f.To, f.Rota, f.Person, f.Limit)
}

// OnCall is who is on call at at: one shift for each Rota that has one then,
// or only rota's when it is set.
func OnCall(ctx context.Context, ws database.Workspace, at time.Time, rota string) ([]Shift, error) {
	return query(ctx, ws, `SELECT rota, person, starts_at, ends_at FROM shifts
		WHERE workspace = $1 AND starts_at <= $2 AND ends_at > $2 AND ($3 = '' OR rota = $3)
		ORDER BY rota`, at, rota)
}

func query(ctx context.Context, ws database.Workspace, statement string, args ...any) ([]Shift, error) {
	rows, err := ws.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Shift{}
	for rows.Next() {
		var s Shift
		if err := rows.Scan(&s.Rota, &s.Person, &s.Start, &s.End); err != nil {
			return nil, err
		}
		s.Start, s.End = s.Start.UTC(), s.End.UTC()
		out = append(out, s)
	}
	return out, rows.Err()
}
