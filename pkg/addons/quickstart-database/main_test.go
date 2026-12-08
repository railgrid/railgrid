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
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/quickstart-database/migrations"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
)

// The add-on installs and its database migrates: what `run` generates from
// it before it serves is generated here, and its migrations are read as the
// add-on reads them when it starts, so a mismatch that only the running
// add-on would report fails `go test` instead. The API group in
// groupversion_info.go must be the one of the CRDs in crds/ (doc.go's
// +groupName), every verb must be on a cluster-scoped kind of that group, an
// endpoint must be the name of no kind, and every migration is named
// <version>_<name>.sql with a version of its own.
func TestTheAddonInstalls(t *testing.T) {
	if _, err := definition(database.New(database.Options{Migrations: migrations.Files()})).Generate(); err != nil {
		t.Fatalf("the add-on would not install: %v", err)
	}
	if err := database.CheckMigrations(migrations.Files()); err != nil {
		t.Fatalf("the database would not migrate: %v", err)
	}
}
