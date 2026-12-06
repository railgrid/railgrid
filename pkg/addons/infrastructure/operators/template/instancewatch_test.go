/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package template

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	krobackend "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend/kro"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

type countingWatcher struct{ watches int }

func (w *countingWatcher) Watch(source.TypedSource[reconcile.Request]) error {
	w.watches++
	return nil
}

// A runtime object's deletion maps to the Template it was materialized from;
// only the instance controller's objects map.
func TestMapRuntimeObjectToTemplate(t *testing.T) {
	obj := &unstructured.Unstructured{}
	obj.SetLabels(map[string]string{kro.LabelManagedBy: kro.ManagedByValue, kro.LabelTemplate: "simple-webapp"})
	if got := mapRuntimeObjectToTemplate(context.Background(), obj); len(got) != 1 || got[0].Name != "simple-webapp" {
		t.Fatalf("requests = %v, want the template", got)
	}
	obj.SetLabels(map[string]string{kro.LabelTemplate: "simple-webapp"})
	if got := mapRuntimeObjectToTemplate(context.Background(), obj); len(got) != 0 {
		t.Fatalf("a foreign object mapped to %v", got)
	}
	// What maps is exactly what the kro backend counts as remaining.
	counted := map[string]string{kro.LabelManagedBy: kro.ManagedByValue, kro.LabelTemplate: "simple-webapp"}
	if !krobackend.RuntimeInstanceSelector("simple-webapp").Matches(labels.Set(counted)) {
		t.Fatal("the teardown count and the watch mapping select different objects")
	}
	if p := deletesOnly(); p.Create(event.TypedCreateEvent[client.Object]{Object: obj}) || !p.Delete(event.TypedDeleteEvent[client.Object]{Object: obj}) {
		t.Fatal("the predicate must pass deletions only")
	}
}

// The deletion watch is registered once per runtime kind, and is waited on
// only after an earlier call saw its informer synced: the count taken on the
// pass that waits must postdate the informer's initial list.
func TestRuntimeDeletionWatchesWaitOnlyAfterAConfirmedSync(t *testing.T) {
	w := &countingWatcher{}
	watches := newRuntimeDeletionWatches(w, nil)
	synced := false
	watches.synced = func(context.Context, schema.GroupVersionKind) bool { return synced }
	tmpl := &infrav1alpha1.Template{Spec: infrav1alpha1.TemplateSpec{InstanceCRD: infrav1alpha1.TemplateInstanceCRD{
		Group: "kro.run", Version: "v1alpha1", Resource: "webapps", Kind: "WebApp",
	}}}
	waitable := func() bool {
		t.Helper()
		ok, err := watches.waitable(context.Background(), tmpl)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if waitable() {
		t.Fatal("waitable before the informer synced")
	}
	synced = true
	if waitable() {
		t.Fatal("waitable on the pass that first saw the sync; its count predates it")
	}
	if !waitable() {
		t.Fatal("not waitable after a confirmed sync")
	}
	if w.watches != 1 {
		t.Fatalf("watches = %d, want 1", w.watches)
	}
	if _, err := watches.waitable(context.Background(), &infrav1alpha1.Template{}); err == nil {
		t.Fatal("a template without an instance kind registered a watch")
	}
}
