/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package vwhealth

import (
	"errors"
	"strings"
	"testing"
)

// A provider that has not finished starting is not broken. Readiness gates
// traffic, so the interesting state is a probe that RAN and failed.
// A transient blip must not pin a provider unready until someone notices.
// An empty slice is normal right after install — kcp has not reconciled it yet
// — and must read as "not yet", not as a bad URL.
type checkerFunc func() error

func (f checkerFunc) Check() error { return f() }

// A leader that holds the lease and watches nothing is the state readiness
// exists to expose: an attached Checker's failure must surface, with its name,
// even while the reachability probe is fine.
func TestAttachedCheckerMakesUnready(t *testing.T) {
	var r Readiness
	detach := r.Attach("controllers", checkerFunc(func() error { return errors.New("not watching endpoint") }))

	err := r.Check()
	if err == nil {
		t.Fatal("failing attached checker reported ready")
	}
	for _, want := range []string{"controllers", "not watching endpoint"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message omits %q: %s", want, err)
		}
	}

	// Detaching — the controller term ended, this replica is no longer the
	// leader — leaves nothing failing.
	detach()
	if err := r.Check(); err != nil {
		t.Errorf("detached checker still reported: %v", err)
	}
}

func TestAttachReplacesByNameAndDetachIsScoped(t *testing.T) {
	var r Readiness
	detachOld := r.Attach("controllers", checkerFunc(func() error { return errors.New("old term") }))
	r.Attach("controllers", checkerFunc(func() error { return errors.New("new term") }))
	if err := r.Check(); err == nil || !strings.Contains(err.Error(), "new term") {
		t.Errorf("second Attach did not replace the first: %v", err)
	}
	// The old term's deferred detach must not remove the new term's checker.
	detachOld()
	if err := r.Check(); err == nil || !strings.Contains(err.Error(), "new term") {
		t.Errorf("stale detach removed the current checker: %v", err)
	}
	if r.Attach("nil", nil) == nil {
		t.Error("Attach(nil) must return a usable detach")
	}
}

// A provider nobody has enabled publishes no endpoints (kcp only publishes a
// shard's URL once the export has a consumer). That is idle, not broken: it
// must read as ready, or the catalog shows a fresh provider as "Not ready" and
// nobody enables it.
