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

package resources

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestDefaultKCPImageIsTheEmbeddedKCP checks that the kcp image
// kcp-operator's shards run by default is built from the kcp commit the hub
// embeds: go.mod's replace of github.com/kcp-dev/kcp names a fork at a
// pseudo-version ending in that commit, and the image's tag is the commit.
// Bumping one without the other runs shards whose flags, or virtual
// workspaces, the hub does not expect.
func TestDefaultKCPImageIsTheEmbeddedKCP(t *testing.T) {
	gomod, err := os.ReadFile("../../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	replace := regexp.MustCompile(`(?m)^replace github\.com/kcp-dev/kcp => github\.com/(\S+) v\S+-([0-9a-f]{12})$`)
	match := replace.FindStringSubmatch(string(gomod))
	if match == nil {
		t.Fatalf("go.mod has no replace of github.com/kcp-dev/kcp at a pseudo-version; %s has to follow wherever kcp comes from now", DefaultKCPImageRepository+":"+DefaultKCPImageTag)
	}
	fork, commit := match[1], match[2]
	if owner := strings.SplitN(fork, "/", 2)[0]; !strings.HasPrefix(DefaultKCPImageRepository, "ghcr.io/"+owner+"/") {
		t.Errorf("the default kcp image %s is not the fork's (%s)", DefaultKCPImageRepository, fork)
	}
	if !strings.HasPrefix(commit, DefaultKCPImageTag) || len(DefaultKCPImageTag) < 7 {
		t.Errorf("the default kcp image's tag %q is not the kcp commit the hub embeds (%s)", DefaultKCPImageTag, commit)
	}
}
