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

package repository

import (
	"context"
	"errors"
	"fmt"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/objectstore"
)

// The artifacts a repository run handed back are kept in the blob store
// under the Run's incarnation, so nothing of a Run deleted and created again
// under its name is reachable from the new one, and deleted with it: the
// Run carries RunArtifactsFinalizer from the moment the first one is kept.

var (
	// ErrNoArtifact is a name the run kept nothing under.
	ErrNoArtifact = errors.New("the run kept no artifact of that name")
	// ErrIntegrity is kept bytes that do not hash to their receipt.
	ErrIntegrity = errors.New("the kept artifact does not match its receipt")
)

// Key is where an artifact of run is kept.
func Key(cluster string, run *agentsv1alpha1.Run, name string) string {
	return prefix(cluster, run) + name
}

func prefix(cluster string, run *agentsv1alpha1.Run) string {
	return "run-artifacts/" + cluster + "/" + string(run.UID) + "/"
}

// Receipt is the run's receipt for name.
func Receipt(run *agentsv1alpha1.Run, name string) (agentsv1alpha1.RunArtifact, bool) {
	for _, a := range run.Status.Artifacts {
		if a.Name == name {
			return a, true
		}
	}
	return agentsv1alpha1.RunArtifact{}, false
}

// Read is an artifact the run kept, checked against its receipt on the
// Run: bytes that changed since are not served.
func (r *Results) Read(ctx context.Context, cluster string, run *agentsv1alpha1.Run, name string) (agentsv1alpha1.RunArtifact, []byte, error) {
	receipt, ok := Receipt(run, name)
	if !ok {
		return receipt, nil, ErrNoArtifact
	}
	if r.Blobs == nil {
		return receipt, nil, errors.New("the add-on has no blob store")
	}
	data, err := r.Blobs.Get(ctx, Key(cluster, run, name))
	if objectstore.IsNotFound(err) {
		return receipt, nil, fmt.Errorf("%w: its bytes are gone", ErrNoArtifact)
	}
	if err != nil {
		return receipt, nil, err
	}
	if int64(len(data)) != receipt.Size || digest(data) != receipt.Digest {
		return receipt, nil, ErrIntegrity
	}
	return receipt, data, nil
}

// Forget deletes every artifact the run kept: what a Run's deletion does
// before its finalizer is released.
func (r *Results) Forget(ctx context.Context, cluster string, run *agentsv1alpha1.Run) error {
	if r.Blobs == nil {
		return nil
	}
	var keys []string
	if err := r.Blobs.List(ctx, prefix(cluster, run), func(o objectstore.Object) error {
		keys = append(keys, o.Key)
		return nil
	}); err != nil {
		return fmt.Errorf("listing run %s's artifacts: %w", run.Name, err)
	}
	for _, key := range keys {
		if err := r.Blobs.Delete(ctx, key); err != nil {
			return fmt.Errorf("deleting artifact %s: %w", key, err)
		}
	}
	return nil
}
