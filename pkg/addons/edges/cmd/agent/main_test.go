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
	"flag"
	"path/filepath"
	"reflect"
	"testing"
)

// install passes on the agent flags given, by flag or environment, and
// never the credential or a password, which the service is not to hold.
func TestPassOn(t *testing.T) {
	t.Setenv("RAILGRID_AGENT_HARNESS", "codex")
	t.Setenv("RAILGRID_AGENT_CREDENTIAL", "secret")
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	_, _ = agentFlags(fs)
	fs.String("unit-name", "", "")
	if err := fs.Parse([]string{"--credential=secret", "--ssh-password=p", "--label=a=1", "--label=b=2", "--ssh-private-key=key", "--unit-name=x", "-v=4"}); err != nil {
		t.Fatal(err)
	}
	got, err := passOn(fs)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := filepath.Abs("key")
	want := []string{"--harness=codex", "--label=a=1", "--label=b=2", "--ssh-private-key=" + key, "--v=4"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
