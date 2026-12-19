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

package extensions

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

type recordedEvent struct {
	name  string
	props map[string]string
}

type fakeRecorder struct {
	events []recordedEvent
}

func (f *fakeRecorder) Record(_ context.Context, name string, props map[string]string) {
	f.events = append(f.events, recordedEvent{name: name, props: props})
}

func TestAddonBindingTelemetryHooks(t *testing.T) {
	e := newEnv(t)
	people(e)
	e.kcp.coreAddon("edges")
	e.kcp.publish("", "edges", "edges.railgrid.ai")
	e.kcp.workspace("o1", "addon-1234")
	_ = e.kcp.EnsureAddon(t.Context(), "o1", "addon-1234", "Widgets")
	e.kcp.publish("o1", "addon-1234", "widgets.acme.io")
	rec := &fakeRecorder{}
	e.mgr.WithTelemetry(rec)

	// Missing add-on records nothing.
	_, err := e.mgr.addonBindings().Create(as("lead", "o1:team"), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: "missing"}}, nil, nil)
	wantCode(t, err, http.StatusNotFound)
	if len(rec.events) != 0 {
		t.Fatalf("failed bind recorded %+v", rec.events)
	}

	// Core add-on records its name once; re-binding is idempotent and records nothing extra.
	_, err = e.mgr.addonBindings().Create(as("lead", "o1:team"), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: "edges"}}, nil, nil)
	wantCode(t, err, 0)
	_, err = e.mgr.addonBindings().Create(as("lead", "o1:team"), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: "edges"}}, nil, nil)
	wantCode(t, err, 0)

	// Organization add-on records org-addon, never its unique name.
	_, err = e.mgr.addonBindings().Create(as("lead", "o1:team"), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: "addon-1234"}}, nil, nil)
	wantCode(t, err, 0)

	want := []recordedEvent{
		{name: "addon_bound", props: map[string]string{"addon": "edges"}},
		{name: "addon_bound", props: map[string]string{"addon": "org-addon"}},
	}
	if !reflect.DeepEqual(rec.events, want) {
		t.Errorf("events = %+v, want %+v", rec.events, want)
	}
}
