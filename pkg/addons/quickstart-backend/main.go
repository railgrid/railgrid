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

// The oncall add-on: an add-on with a backend, a controller and a database,
// the whole of what an add-on can be, and the one to start such an add-on
// from.
//
//	apis/v1alpha1/   the API: one kind, Rota (who takes turns, from when)
//	crds/            its CustomResourceDefinition, generated from the types
//	migrations/      the database's schema: the planned shifts
//	shifts/          the plan, and every statement made on the database
//	controllers/     the reconciler: plans a Rota's shifts into the database
//	                 when its spec changes, and says so in its status
//	backend.go       the backend endpoints the pages call: shifts, on-call
//	tools.go         its MCP tools: who_is_on_call and list_shifts
//	main.go          the add-on: its kinds, endpoints, tools, reconciler,
//	                 database and pages
//	portal/          its pages in the console (make portal)
//
// A Rota is a kind: what users manage, in kcp. Its shifts are rows of the
// add-on's Postgres (RAILGRID_ADDON_DATABASE_URL), derived from it by the
// reconciler: a collection no object could hold, queried by time and person
// across every Rota of a workspace. The backend serves those questions as
// workspace resources of the add-on's API, reached through kcp:
//
//	GET /clusters/<workspace>/apis/oncall.railgrid.ai/v1alpha1/shifts?from=&to=&rota=&person=
//	GET /clusters/<workspace>/apis/oncall.railgrid.ai/v1alpha1/on-call[/<rota>][?at=]
package main

import (
	"embed"
	"io/fs"

	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	oncallv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart-backend/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-backend/controllers"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-backend/migrations"
	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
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

var rotas = oncallv1alpha1.SchemeGroupVersion.WithResource("rotas")

func main() {
	addon.Main(definition(database.New(database.Options{Migrations: migrations.Files()})))
}

// definition is the add-on: everything it is, in one value, which main runs
// and main_test.go checks installs. db is its database, which the add-on's
// server starts.
func definition(db *database.DB) addon.Addon {
	return addon.Addon{
		Name:        "oncall",
		Group:       oncallv1alpha1.GroupName,
		Version:     oncallv1alpha1.Version,
		AddToScheme: oncallv1alpha1.AddToScheme,
		CRDs:        crds(),
		Spec: extensionsv1alpha1.AddonSpec{
			Description: "On-call rotas and who is on call: the add-on with a backend, a controller and a database new ones start from.",
			// addon.SVGLogo encodes an inline SVG that the console renders as
			// an accent-colored icon in the header and sidebar.
			Logo: addon.SVGLogo(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="#8b6bff" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" width="24" height="24"><circle cx="12" cy="12" r="10" /><polyline points="12 6 12 12 16 14" /></svg>`),
		},
		Endpoints:    endpoints(db),
		Tools:        tools(db),
		Controllers:  []func(mcmanager.Manager) error{controllers.SetupRotas(db)},
		Dependencies: []addon.Dependency{db},
		UI: &addon.UI{
			Files: portalFiles(),
			Pages: []extensionsv1alpha1.AddonPage{
				{DisplayName: "On call", Path: "on-call"},
				{DisplayName: "Rotas", Path: "rotas"},
			},
			ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{
				{Resource: "rotas", PathTemplate: "rotas/{name}"},
			},
		},
	}
}
