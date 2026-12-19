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

package addon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

const (
	// EnvUIDir names a directory the add-on serves its micro-frontend from
	// instead of the copy built into the binary: portal/dist of a checkout,
	// in development. Each file is read from disk on every request, so a
	// rebuilt bundle is served at once, without a new binary.
	EnvUIDir = "RAILGRID_ADDON_UI_DIR"
	// UIScript is the micro-frontend's one script, which the console loads.
	UIScript = "main.js"
)

// UI is the add-on's micro-frontend: its pages in the console. The console
// loads one classic script, main.js, into its own document; the script
// defines one custom element and renders the add-on's pages in it from the
// element's railgridContext.
//
// The files are served as the objects of the workspace resource "ui" of the
// add-on's API (virtualworkspace.UIResource), in its Group and Version. The
// hub reads them from the add-on's own workspace, and init names them in the
// workspace's Addon (spec.ui).
type UI struct {
	// Files is the built bundle, main.js at its root: usually portal/dist,
	// embedded with //go:embed all:portal/dist and taken apart with fs.Sub.
	// A bundle without main.js (a binary built before its portal) is served
	// as it is, and init offers the add-on without pages.
	Files fs.FS
	// Section places the add-on in the console's workspace navigation ("work"
	// or "workspace"). Unset leaves placement to the console's default.
	Section extensionsv1alpha1.AddonUISection
	// Pages are the add-on's sections, listed below it in the console's
	// navigation in this order.
	Pages []extensionsv1alpha1.AddonPage
	// ResourceRoutes say which page shows one object of a resource of the
	// add-on's API: where an object an assistant cites in a reply links.
	ResourceRoutes []extensionsv1alpha1.AddonResourceRoute
	// Dock mounts the add-on's element over every console page of a
	// workspace that binds it, as well as on its own pages: the element sees
	// the dock field of its context set there, and draws a launcher and
	// floating windows instead of a page.
	Dock bool
}

func (u *UI) validate() error {
	if u.Files == nil {
		return errors.New("UI.Files is required: the built bundle, main.js at its root")
	}
	switch u.Section {
	case "", extensionsv1alpha1.AddonUISectionWork, extensionsv1alpha1.AddonUISectionWorkspace:
	default:
		return fmt.Errorf("UI section %q must be %q or %q", u.Section, extensionsv1alpha1.AddonUISectionWork, extensionsv1alpha1.AddonUISectionWorkspace)
	}
	for _, route := range u.ResourceRoutes {
		if route.Resource == "" {
			return errors.New("a UI resource route names no resource")
		}
		if route.PathTemplate != "" && !strings.Contains(route.PathTemplate, "{name}") {
			return fmt.Errorf("UI resource route %s: pathTemplate %q does not contain {name}", route.Resource, route.PathTemplate)
		}
	}
	return nil
}

// uiFiles is what the add-on serves as its micro-frontend: the directory
// EnvUIDir names when it is set, else the bundle built into the binary. Nil
// when the add-on has no UI.
func (a Addon) uiFiles() fs.FS {
	if a.UI == nil {
		return nil
	}
	if dir := strings.TrimSpace(os.Getenv(EnvUIDir)); dir != "" {
		return os.DirFS(dir)
	}
	return a.UI.Files
}

// uiSpec is the Addon's spec.ui: the add-on's API, which serves the files,
// and the pages. Nil when there is no UI, or no main.js to load: an Addon
// that names pages the console cannot load shows an error where it would
// show nothing.
func (a Addon) uiSpec() (*extensionsv1alpha1.AddonUI, error) {
	files := a.uiFiles()
	if files == nil {
		return nil, nil
	}
	if _, err := fs.Stat(files, UIScript); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading the micro-frontend's %s: %w", UIScript, err)
	}
	return &extensionsv1alpha1.AddonUI{
		Group:          a.Group,
		Version:        a.Version,
		Section:        a.UI.Section,
		Pages:          a.UI.Pages,
		ResourceRoutes: a.UI.ResourceRoutes,
		Dock:           a.UI.Dock,
	}, nil
}
