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

// The guestbook add-on: the quickstart add-on with a database. The smallest
// add-on that keeps data no object could hold, and the one to start an
// add-on with a database from.
//
//	apis/v1alpha1/   the API: one kind, Guestbook (the book, in kcp)
//	crds/            its CustomResourceDefinition, generated from the types
//	migrations/      the database's schema: the signatures, one row each
//	entries/         every statement the add-on makes on the database
//	controllers/     the reconciler: the book's status, and its rows deleted
//	                 with it (a finalizer)
//	main.go          the add-on: its kinds, its verbs, its database, its pages
//	tools.go         its MCP tools: list_guestbooks and sign_guestbook
//	portal/          its pages in the console (make portal)
//
// The book is a kind: what users manage, in kcp, watched and authorized
// there. Its signatures are rows of the add-on's Postgres
// (RAILGRID_ADDON_DATABASE_URL), reached through verbs on the book:
//
//	POST /clusters/<workspace>/apis/guestbook.railgrid.ai/v1alpha1/guestbooks/<name>/sign     {"input": {"message": ...}}
//	GET  /clusters/<workspace>/apis/guestbook.railgrid.ai/v1alpha1/guestbooks/<name>/entries?limit=&before=
//
// kcp let the caller use the verb and read the book before the call got
// here; the rows read are the book's, so nothing more is asked.
package main

import (
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	guestbookv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart-database/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-database/controllers"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-database/entries"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-database/migrations"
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

var guestbooks = guestbookv1alpha1.SchemeGroupVersion.WithResource("guestbooks")

// guestbook reads the book a verb is on, as the add-on, or answers the call
// with why not.
func guestbook(w http.ResponseWriter, r *http.Request, call addon.Call) (*guestbookv1alpha1.Guestbook, bool) {
	object, err := call.Workspace.Resource(guestbooks).Get(r.Context(), call.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		addon.Fail(w, http.StatusNotFound, "NotFound", "no Guestbook "+call.Name)
		return nil, false
	}
	if err != nil {
		addon.Fail(w, http.StatusBadGateway, "Unavailable", "reading the Guestbook failed")
		return nil, false
	}
	var book guestbookv1alpha1.Guestbook
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &book); err != nil {
		addon.Fail(w, http.StatusInternalServerError, "Internal", "the Guestbook cannot be read")
		return nil, false
	}
	return &book, true
}

// sign adds the caller's signature to the book.
func sign(db *database.DB) func(http.ResponseWriter, *http.Request, addon.Call) {
	return func(w http.ResponseWriter, r *http.Request, call addon.Call) {
		var in struct {
			Message string `json:"message"`
		}
		if err := addon.Input(r, &in); err != nil {
			if errors.Is(err, addon.ErrInputTooLarge) {
				addon.Fail(w, http.StatusRequestEntityTooLarge, "PayloadTooLarge", err.Error())
				return
			}
			addon.Fail(w, http.StatusBadRequest, "BadInput", err.Error())
			return
		}
		if err := entries.CheckMessage(in.Message); err != nil {
			addon.Fail(w, http.StatusBadRequest, "BadInput", err.Error())
			return
		}
		book, ok := guestbook(w, r, call)
		if !ok {
			return
		}
		if book.DeletionTimestamp != nil || book.Spec.Closed {
			addon.Fail(w, http.StatusConflict, "Closed", "the Guestbook "+call.Name+" takes no more signatures")
			return
		}
		entry, err := entries.Sign(r.Context(), db.Workspace(call.Cluster), string(book.UID), call.Caller.GetName(), in.Message)
		if err != nil {
			databaseFailed(w, r, err)
			return
		}
		addon.Result(w, entry)
	}
}

// readEntries answers with a page of the book's entries, newest first:
// ?limit= of them (50 unset), ?before= an entry's id for older ones.
func readEntries(db *database.DB) func(http.ResponseWriter, *http.Request, addon.Call) {
	return func(w http.ResponseWriter, r *http.Request, call addon.Call) {
		query := r.URL.Query()
		before, _ := strconv.ParseInt(query.Get("before"), 10, 64)
		limit, _ := strconv.Atoi(query.Get("limit"))
		book, ok := guestbook(w, r, call)
		if !ok {
			return
		}
		page, err := entries.List(r.Context(), db.Workspace(call.Cluster), string(book.UID), before, limit)
		if err != nil {
			databaseFailed(w, r, err)
			return
		}
		addon.Result(w, page)
	}
}

// databaseFailed answers a call the database could not serve. The error
// itself is the add-on's to read in its log, not the caller's.
func databaseFailed(w http.ResponseWriter, r *http.Request, err error) {
	klog.FromContext(r.Context()).Error(err, "The database failed a call")
	w.Header().Set("Retry-After", "5")
	addon.Fail(w, http.StatusServiceUnavailable, "DatabaseUnavailable", "the add-on's database cannot serve this now; try again shortly")
}

func main() {
	addon.Main(definition(database.New(database.Options{Migrations: migrations.Files()})))
}

// definition is the add-on: everything it is, in one value, which main runs
// and main_test.go checks installs. db is its database, which the add-on's
// server starts.
func definition(db *database.DB) addon.Addon {
	return addon.Addon{
		Name:        "guestbook",
		Group:       guestbookv1alpha1.GroupName,
		Version:     guestbookv1alpha1.Version,
		AddToScheme: guestbookv1alpha1.AddToScheme,
		CRDs:        crds(),
		Spec: extensionsv1alpha1.AddonSpec{
			Description: "Guestbooks people sign: the add-on with a database new ones start from.",
			// addon.SVGLogo encodes an inline SVG that the console renders as
			// an accent-colored icon in the header and sidebar.
			Logo: addon.SVGLogo(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="#8b6bff" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" width="24" height="24"><path d="M2 3h6a4 4 0 0 1 4 4v14a3 3 0 0 0-3-3H2z" /><path d="M22 3h-6a4 4 0 0 0-4 4v14a3 3 0 0 1 3-3h7z" /></svg>`),
		},
		Verbs: []addon.Verb{
			{Resource: "guestbooks", Name: "sign", Handle: sign(db)},
			{Resource: "guestbooks", Name: "entries", Handle: readEntries(db)},
		},
		Tools:        tools(db),
		Controllers:  []func(mcmanager.Manager) error{controllers.SetupGuestbooks(db)},
		Dependencies: []addon.Dependency{db},
		UI: &addon.UI{
			Files: portalFiles(),
			Pages: []extensionsv1alpha1.AddonPage{
				{DisplayName: "Guestbooks", Path: "guestbooks"},
			},
			ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{
				{Resource: "guestbooks", PathTemplate: "guestbooks/{name}"},
			},
		},
	}
}
