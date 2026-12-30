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

// The quickstart add-on: the smallest add-on that is a whole one, and the
// one to start a new add-on from.
//
//	apis/v1alpha1/   the API: one kind, Greeting
//	crds/            its CustomResourceDefinition, generated from the types
//	controllers/     the reconciler that writes a Greeting's message
//	main.go          the add-on: its kinds, its one verb, its reconcilers, its pages
//	tools.go         its MCP tools: list_greetings and create_greeting
//	portal/          its pages in the console: a Vite + Vue micro-frontend,
//	                 built to portal/dist/main.js and embedded (make portal)
//
// It runs anywhere that reaches kcp and that kcp reaches, with the kubeconfig
// of an add-on workspace:
//
//	quickstart run --url https://<where kcp reaches this server>
//
// That installs the API into the workspace, offers the add-on to the
// organization's workspaces, and serves it. A workspace that binds it gets
// Greetings: creating one has the add-on write its message, and
//
//	POST /clusters/<workspace>/apis/quickstart.railgrid.ai/v1alpha1/greetings/<name>/greet
//
// has it say so. Its tools are in the workspace's MCP endpoint, which the
// hub serves at /services/mcp/clusters/<workspace>/mcp, as
// <binding>__list_greetings and <binding>__create_greeting. Its pages are in
// the console, below the add-on in the workspace's navigation: the list of
// Greetings, one Greeting with its status and the greet verb, and a form to
// create one.
package main

import (
	"embed"
	"io/fs"
	"net/http"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	quickstartv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/quickstart/controllers"
	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

//go:embed crds/*.yaml
var crdFiles embed.FS

func crds() fs.FS {
	files, err := fs.Sub(crdFiles, "crds")
	if err != nil {
		panic(err)
	}
	return files
}

// portalDist is the built micro-frontend (portal/dist/main.js). A checkout
// has only portal/dist/.gitkeep there until the portal is built: the binary
// then builds and serves, and offers the add-on without pages.
//
//go:embed all:portal/dist
var portalDist embed.FS

func portalFiles() fs.FS {
	files, err := fs.Sub(portalDist, "portal/dist")
	if err != nil {
		panic(err)
	}
	return files
}

var greetings = quickstartv1alpha1.SchemeGroupVersion.WithResource("greetings")

// greet says a Greeting's message to whoever calls. kcp let the caller read
// the Greeting before the call got here; the add-on reads it as itself.
func greet(w http.ResponseWriter, r *http.Request, call addon.Call) {
	object, err := call.Workspace.Resource(greetings).Get(r.Context(), call.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		addon.Fail(w, http.StatusNotFound, "NotFound", "no Greeting "+call.Name)
		return
	}
	if err != nil {
		addon.Fail(w, http.StatusBadGateway, "Unavailable", "reading the Greeting failed")
		return
	}
	var greeting quickstartv1alpha1.Greeting
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &greeting); err != nil {
		addon.Fail(w, http.StatusInternalServerError, "Internal", "the Greeting cannot be read")
		return
	}
	addon.Result(w, map[string]any{
		"message": controllers.Message(&greeting),
		"to":      call.Caller.GetName(),
	})
}

func main() {
	addon.Main(definition())
}

// definition is the add-on: everything it is, in one value, which main runs
// and main_test.go checks installs.
func definition() addon.Addon {
	return addon.Addon{
		Name:        "quickstart",
		Group:       quickstartv1alpha1.GroupName,
		Version:     quickstartv1alpha1.Version,
		AddToScheme: quickstartv1alpha1.AddToScheme,
		CRDs:        crds(),
		Spec: extensionsv1alpha1.AddonSpec{
			Description: "Greetings: the add-on new add-ons start from.",
			// addon.SVGLogo encodes an inline SVG that the console renders as
			// an accent-colored icon in the header and sidebar.
			Logo: addon.SVGLogo(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="#8b6bff" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" width="24" height="24"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" /></svg>`),
		},
		Verbs: []addon.Verb{
			{Resource: "greetings", Name: "greet", Handle: greet},
		},
		Tools:       tools,
		Controllers: []func(mcmanager.Manager) error{controllers.SetupGreetings},
		// The pages. Paths are below the add-on's own page in the console;
		// portal/src/routes.ts serves them.
		UI: &addon.UI{
			Files: portalFiles(),
			Pages: []extensionsv1alpha1.AddonPage{
				{DisplayName: "Greetings", Path: "greetings"},
			},
			// A Greeting an assistant cites in a reply links to its page.
			ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{
				{Resource: "greetings", PathTemplate: "greetings/{name}"},
			},
		},
	}
}
