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

package telemetry

import (
	"context"
	"reflect"
	"testing"
	"testing/synctest"
	"time"
)

func TestReporterBuildsTheWholeReport(t *testing.T) {
	r := NewReporter(nil, "instance-1", "v0.4.6", nil)
	client, event := r.build(Report{
		KCP: "embedded", Auth: "oidc", Organizations: 7, Users: 143,
		Addons: []string{"edges", "acme-billing", "agents", "org-addon", "data-warehouse"},
	})
	wantClient := Client{ID: "instance-1", UserAgent: "Mozilla/5.0 (X11; Linux x86_64) railgrid-hub/v0.4.6"}
	if client != wantClient {
		t.Errorf("client = %+v, want %+v", client, wantClient)
	}
	want := Event{Type: "event", Name: "instance_report", Route: "/hub", Props: map[string]string{
		"version": "v0.4.6", "kcp": "embedded", "auth": "oidc",
		"organizations": "6-20", "users": "101-500",
		"addons": "agents,data-warehouse,edges", "other_addons": "2-5",
	}}
	if !reflect.DeepEqual(event, want) {
		t.Errorf("event\n got %+v\nwant %+v", event, want)
	}

	// What the hub could not read is left out, not reported as zero.
	_, event = r.build(Report{Organizations: -1, Users: -1})
	if want := map[string]string{"version": "v0.4.6", "other_addons": "0"}; !reflect.DeepEqual(event.Props, want) {
		t.Errorf("unknowns: got %v, want %v", event.Props, want)
	}
}

func TestReporterWaitsThenReportsDaily(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := recordingSink{got: make(chan queued, 8)}
		r := NewReporter(sink, "instance-1", "v0.4.6", func(context.Context) Report { return Report{KCP: "external"} })
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go r.Run(ctx)

		time.Sleep(instanceReportDelay - time.Second)
		synctest.Wait()
		if len(sink.got) != 0 {
			t.Fatal("a hub that has only just started must not have reported")
		}
		time.Sleep(instanceReportDelay + 2*time.Second)
		synctest.Wait()
		if len(sink.got) != 1 {
			t.Fatalf("reports after the delay = %d, want 1", len(sink.got))
		}
		time.Sleep(2*instanceReportInterval + time.Second)
		synctest.Wait()
		if len(sink.got) != 3 {
			t.Fatalf("reports after two more days = %d, want 3", len(sink.got))
		}
	})
}
