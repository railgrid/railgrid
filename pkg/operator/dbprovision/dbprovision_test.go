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

package dbprovision

import (
	"strings"
	"testing"
)

// A new pod's address is admitted by the network-policy controller a moment
// after the pod starts, and every Job retry is a new pod: psql, which tries
// once, must run only after Postgres has accepted a connection.
func TestProvisionWaitsForAConnectionBeforePsql(t *testing.T) {
	shell := provisionCommand[len(provisionCommand)-1]
	wait := strings.Index(shell, "until pg_isready ")
	psql := strings.Index(shell, "exec psql ")
	if wait < 0 || psql < 0 || wait > psql {
		t.Fatalf("provision command does not wait with pg_isready before psql:\n%s", shell)
	}
	if !strings.Contains(shell[wait:psql], `--dbname="$ADMIN_DATABASE_URL"`) {
		t.Fatalf("pg_isready does not check the admin URL psql connects to:\n%s", shell)
	}
}
