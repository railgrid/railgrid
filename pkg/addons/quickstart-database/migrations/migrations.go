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

// Package migrations is the add-on's database schema: the .sql files here,
// built into the binary and applied in the order of their numbers when it
// starts (sdk/database). Until the add-on is first promoted, edit them
// freely: the development database is rebuilt when they diverge from what it
// applied. Once one reached production, never edit it: add a file with the
// next number to change the schema.
package migrations

import (
	"embed"
	"io/fs"
)

//go:embed *.sql
var files embed.FS

// Files is the migrations.
func Files() fs.FS { return files }
