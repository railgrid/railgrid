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

package shifts_test

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	oncallv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart-backend/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-backend/migrations"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-backend/shifts"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database/databasetest"
)

var monday = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

func rota(name string, hours, weeks int32, members ...string) *oncallv1alpha1.Rota {
	r := &oncallv1alpha1.Rota{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       oncallv1alpha1.RotaSpec{Start: metav1.NewTime(monday), ShiftHours: hours, Weeks: weeks},
	}
	for _, m := range members {
		r.Spec.Members = append(r.Spec.Members, oncallv1alpha1.RotaMember{Name: m})
	}
	return r
}

// The members take turns from the start, shift after shift, until the
// weeks are up; the last shift ends there even when the length does not
// divide them.
func TestPlan(t *testing.T) {
	planned := shifts.Plan(rota("ops", 24, 1, "alice", "bob", "carol"))
	if len(planned) != 7 {
		t.Fatalf("a week of daily shifts is %d shifts", len(planned))
	}
	for i, want := range []string{"alice", "bob", "carol", "alice", "bob", "carol", "alice"} {
		if planned[i].Person != want || planned[i].Rota != "ops" || !planned[i].Start.Equal(monday.Add(time.Duration(i)*24*time.Hour)) {
			t.Fatalf("shift %d is %+v, want %s's", i, planned[i], want)
		}
	}
	odd := shifts.Plan(rota("ops", 100, 1, "alice"))
	if len(odd) != 2 || !odd[1].End.Equal(monday.Add(7*24*time.Hour)) || odd[1].End.Sub(odd[1].Start) != 68*time.Hour {
		t.Fatalf("100-hour shifts in a week: %+v", odd)
	}
	if defaults := shifts.Plan(rota("ops", 0, 0, "alice")); len(defaults) != 28 {
		t.Fatalf("the defaults plan %d shifts, want 4 weeks of daily ones", len(defaults))
	}
	if none := shifts.Plan(rota("ops", 24, 1)); len(none) != 0 {
		t.Fatalf("no members planned %v", none)
	}
}

// Shifts are replaced whole, read by window, person and rota, and who is on
// call is one shift per Rota; another workspace's never show.
func TestShifts(t *testing.T) {
	db := databasetest.Open(t, migrations.Files())
	ctx := t.Context()
	team, other := db.Workspace("team1"), db.Workspace("team2")
	if err := shifts.Replace(ctx, team, "uid-ops", shifts.Plan(rota("ops", 24, 2, "alice", "bob"))); err != nil {
		t.Fatal(err)
	}
	if err := shifts.Replace(ctx, team, "uid-db", shifts.Plan(rota("db", 12, 1, "carol"))); err != nil {
		t.Fatal(err)
	}
	if err := shifts.Replace(ctx, other, "uid-ops", shifts.Plan(rota("ops", 24, 1, "mallory"))); err != nil {
		t.Fatal(err)
	}

	week, err := shifts.Window(ctx, team, shifts.Filter{From: monday, To: monday.Add(7 * 24 * time.Hour)})
	if err != nil || len(week) != 7+14 {
		t.Fatalf("the first week: %d shifts, %v", len(week), err)
	}
	alice, err := shifts.Window(ctx, team, shifts.Filter{From: monday, To: monday.Add(14 * 24 * time.Hour), Person: "alice"})
	if err != nil || len(alice) != 7 {
		t.Fatalf("alice's shifts: %d, %v", len(alice), err)
	}
	ops, err := shifts.Window(ctx, team, shifts.Filter{From: monday, To: monday.Add(time.Hour), Rota: "ops"})
	if err != nil || len(ops) != 1 || ops[0].Person != "alice" {
		t.Fatalf("ops in the first hour: %+v, %v", ops, err)
	}

	onCall, err := shifts.OnCall(ctx, team, monday.Add(36*time.Hour), "")
	if err != nil || len(onCall) != 2 || onCall[0].Rota != "db" || onCall[0].Person != "carol" || onCall[1].Rota != "ops" || onCall[1].Person != "bob" {
		t.Fatalf("on call a day and a half in: %+v, %v", onCall, err)
	}
	if onCall, err := shifts.OnCall(ctx, team, monday.Add(-time.Hour), ""); err != nil || len(onCall) != 0 {
		t.Fatalf("on call before anything starts: %+v, %v", onCall, err)
	}

	// A new plan replaces the old one whole.
	if err := shifts.Replace(ctx, team, "uid-ops", shifts.Plan(rota("ops", 24, 1, "dave"))); err != nil {
		t.Fatal(err)
	}
	ops, err = shifts.Window(ctx, team, shifts.Filter{From: monday, To: monday.Add(14 * 24 * time.Hour), Rota: "ops"})
	if err != nil || len(ops) != 7 || ops[0].Person != "dave" {
		t.Fatalf("ops after it was planned again: %+v, %v", ops, err)
	}
	if err := shifts.Delete(ctx, team, "uid-ops"); err != nil {
		t.Fatal(err)
	}
	if onCall, err := shifts.OnCall(ctx, team, monday, "ops"); err != nil || len(onCall) != 0 {
		t.Fatalf("ops after it was deleted: %+v, %v", onCall, err)
	}
	if onCall, err := shifts.OnCall(ctx, other, monday, ""); err != nil || len(onCall) != 1 || onCall[0].Person != "mallory" {
		t.Fatalf("the other workspace: %+v, %v", onCall, err)
	}
}
