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

package verbs

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
)

// ErrGone is an object Await waited on that was deleted, or replaced by
// another incarnation.
var ErrGone = errors.New("the object is gone")

// Await waits, on its events, until done holds for obj (read first by its
// name, then followed by a watch), or until ctx ends. obj is left as last
// seen. It is how a verb waits for a reconciler that answers on the object:
// one read, then the object's own events, never a poll.
func Await(ctx context.Context, ws Workspace, obj client.Object, done func() bool) error {
	key := client.ObjectKeyFromObject(obj)
	uid := obj.GetUID()
	watcher, ok := ws.Client.(client.WithWatch)
	if !ok {
		if ws.Config == nil {
			return errors.New("the workspace's client cannot watch")
		}
		var err error
		if watcher, err = client.NewWithWatch(ws.Config, client.Options{Scheme: ws.Client.Scheme(), Mapper: ws.Client.RESTMapper()}); err != nil {
			return err
		}
	}
	gvk, err := apiutil.GVKForObject(obj, ws.Client.Scheme())
	if err != nil {
		return err
	}
	raw, err := ws.Client.Scheme().New(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
	if err != nil {
		return err
	}
	list, ok := raw.(client.ObjectList)
	if !ok {
		return fmt.Errorf("%s has no list kind", gvk.Kind)
	}
	for {
		// The watch first, then the read: a change between the two is in
		// the watch, never lost.
		w, err := watcher.Watch(ctx, list, client.MatchingFields{"metadata.name": key.Name})
		if err != nil {
			return err
		}
		finished, err := readThenFollow(ctx, ws, w, key, obj, uid, done)
		w.Stop()
		if finished || err != nil {
			return err
		}
		// The watch ended: watch and read again.
	}
}

// readThenFollow reads obj, then follows w until done holds, the object
// goes, or w ends (false, nil).
func readThenFollow(ctx context.Context, ws Workspace, w watch.Interface, key client.ObjectKey, obj client.Object, uid types.UID, done func() bool) (bool, error) {
	if err := ws.Client.Get(ctx, key, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return true, ErrGone
		}
		return true, err
	}
	if uid != "" && obj.GetUID() != uid {
		return true, ErrGone
	}
	if done() {
		return true, nil
	}
	return follow(ctx, w, obj, key.Name, uid, done)
}

// follow reads w until done holds, the object goes, or w ends (false, nil).
func follow(ctx context.Context, w watch.Interface, obj client.Object, name string, uid types.UID, done func() bool) (bool, error) {
	for {
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case event, ok := <-w.ResultChan():
			if !ok {
				return false, nil
			}
			seen, ok := event.Object.(client.Object)
			if !ok || seen.GetName() != name {
				continue
			}
			if event.Type == watch.Deleted || (uid != "" && seen.GetUID() != uid) {
				return true, ErrGone
			}
			if event.Type != watch.Added && event.Type != watch.Modified {
				continue
			}
			dst, src := reflect.ValueOf(obj), reflect.ValueOf(seen)
			if dst.Type() != src.Type() {
				continue
			}
			dst.Elem().Set(src.Elem())
			if done() {
				return true, nil
			}
		}
	}
}
