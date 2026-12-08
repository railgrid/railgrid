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

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/quickstart-backend/shifts"
	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
)

// maxWindow is the longest stretch of time one request reads shifts of.
const maxWindow = 92 * 24 * time.Hour

// endpoints are the add-on's backend: what its pages, and anyone kcp lets
// use them, ask of the shifts across every Rota of a workspace.
//
//	GET .../shifts?from=&to=&rota=&person=&limit=   the shifts in a window (from now, a week, unset)
//	GET .../on-call[?at=]                           who is on call on each Rota (now, unset)
//	GET .../on-call/<rota>[?at=]                    who is on call on one
//
// kcp let the caller use the endpoint. The shifts are the Rotas' plan, so
// each endpoint also asks kcp whether the caller may read the Rotas.
func endpoints(db *database.DB) []addon.Endpoint {
	return []addon.Endpoint{
		{Name: "shifts", Handle: func(w http.ResponseWriter, r *http.Request, call addon.Call) {
			if !onlyGET(w, r, call) {
				return
			}
			filter, err := window(r.URL.Query())
			if err != nil {
				addon.Fail(w, http.StatusBadRequest, "BadInput", err.Error())
				return
			}
			if err := mayReadRotas(r.Context(), call, filter.Rota); err != nil {
				addon.Fail(w, http.StatusForbidden, "Forbidden", err.Error())
				return
			}
			found, err := shifts.Window(r.Context(), db.Workspace(call.Cluster), filter)
			if err != nil {
				databaseFailed(w, r, err)
				return
			}
			addon.Result(w, map[string]any{"from": filter.From, "to": filter.To, "shifts": found})
		}},
		{Name: "on-call", Handle: func(w http.ResponseWriter, r *http.Request, call addon.Call) {
			if !onlyGET(w, r, call) {
				return
			}
			at, err := timeValue(r.URL.Query(), "at", time.Now())
			if err != nil {
				addon.Fail(w, http.StatusBadRequest, "BadInput", err.Error())
				return
			}
			if err := mayReadRotas(r.Context(), call, call.Name); err != nil {
				addon.Fail(w, http.StatusForbidden, "Forbidden", err.Error())
				return
			}
			found, err := shifts.OnCall(r.Context(), db.Workspace(call.Cluster), at, call.Name)
			if err != nil {
				databaseFailed(w, r, err)
				return
			}
			addon.Result(w, map[string]any{"at": at.UTC(), "onCall": found})
		}},
	}
}

// onlyGET refuses anything but reading: the shifts are the reconciler's to
// write, from the Rotas.
func onlyGET(w http.ResponseWriter, r *http.Request, call addon.Call) bool {
	if r.Method == http.MethodGet {
		return true
	}
	w.Header().Set("Allow", http.MethodGet)
	addon.Fail(w, http.StatusMethodNotAllowed, "MethodNotAllowed", fmt.Sprintf("%s is read-only: %s is not served", call.Resource, r.Method))
	return false
}

// window is the shifts a query (or a tool's arguments) asks for: from and
// to are RFC 3339 times, from now and a week after from when unset.
func window(query url.Values) (shifts.Filter, error) {
	from, err := timeValue(query, "from", time.Now())
	if err != nil {
		return shifts.Filter{}, err
	}
	to, err := timeValue(query, "to", from.Add(7*24*time.Hour))
	if err != nil {
		return shifts.Filter{}, err
	}
	if !to.After(from) || to.Sub(from) > maxWindow {
		return shifts.Filter{}, fmt.Errorf("to is after from, and at most %d days later", int(maxWindow.Hours()/24))
	}
	limit, _ := strconv.Atoi(query.Get("limit"))
	return shifts.Filter{From: from, To: to, Rota: query.Get("rota"), Person: query.Get("person"), Limit: limit}, nil
}

// timeValue is the value name as an RFC 3339 time, or fallback when it is
// unset.
func timeValue(query url.Values, name string, fallback time.Time) (time.Time, error) {
	value := query.Get(name)
	if value == "" {
		return fallback, nil
	}
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s is an RFC 3339 time, such as 2026-12-07T09:00:00Z", name)
	}
	return t, nil
}

// mayReadRotas asks kcp whether the caller may list the workspace's Rotas,
// or read the one named, and says so in words when they may not.
func mayReadRotas(ctx context.Context, call addon.Call, name string) error {
	verb := "list"
	if name != "" {
		verb = "get"
	}
	allowed, err := call.Allowed(ctx, authorizationv1.ResourceAttributes{
		Group: rotas.Group, Version: rotas.Version, Resource: rotas.Resource, Name: name, Verb: verb,
	})
	if err != nil {
		return fmt.Errorf("asking whether you may %s rotas failed: %w", verb, err)
	}
	if !allowed {
		return errors.New("you may not " + verb + " rotas in this workspace, whose plan the shifts are")
	}
	return nil
}

// databaseFailed answers a call the database could not serve. The error
// itself is the add-on's to read in its log, not the caller's.
func databaseFailed(w http.ResponseWriter, r *http.Request, err error) {
	klog.FromContext(r.Context()).Error(err, "The database failed a call")
	w.Header().Set("Retry-After", "5")
	addon.Fail(w, http.StatusServiceUnavailable, "DatabaseUnavailable", "the add-on's database cannot serve this now; try again shortly")
}
