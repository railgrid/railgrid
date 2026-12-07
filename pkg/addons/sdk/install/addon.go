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

package install

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// PublishAddon brings the Addon of the workspace cl addresses to spec. The
// hub created that Addon with the workspace and named it after it, whatever
// the add-on calls itself: a core add-on's is its own name, an
// organization's the name the hub gave its request. Naming an export there is
// what puts the add-on into the catalog.
//
// A spec without a display name keeps the one the Addon has: the one its
// request asked for.
func PublishAddon(ctx context.Context, cl dynamic.Interface, spec extensionsv1alpha1.AddonSpec) error {
	path, err := workspacePathOf(ctx, cl)
	if err != nil {
		return fmt.Errorf("resolving the workspace's Addon: %w", err)
	}
	name := path[strings.LastIndex(path, ":")+1:]
	current, err := cl.Resource(addonGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("workspace %s has no Addon %q: it is not an add-on's workspace (ask for one with a Request, or name a core add-on in the hub's --core-addons)", path, name)
	}
	if err != nil {
		return fmt.Errorf("reading Addon %s: %w", name, err)
	}
	if spec.DisplayName == "" {
		spec.DisplayName, _, _ = unstructured.NestedString(current.Object, "spec", "displayName")
	}
	desired, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)
	if err != nil {
		return err
	}
	if reflect.DeepEqual(current.Object["spec"], desired) {
		return nil
	}
	current.Object["spec"] = desired
	if _, err := cl.Resource(addonGVR).Update(ctx, current, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("updating Addon %s: %w", name, err)
	}
	return nil
}
