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

package local

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// images are the images of the release the Platform runs: the operator's,
// the hub's, Dex's, and each add-on's, whose init the operator runs from it
// even when the hub serves the add-on. A custom add-on's image is not one of
// them: it is of a release of its own, not built under --version, so
// --load-images has nothing to load and the cluster pulls it.
func (e *environment) images() []string {
	names := []string{"operator", resources.ComponentHub, resources.ComponentDex}
	for _, name := range e.Addons {
		if _, custom := customAddons[name]; !custom {
			names = append(names, name)
		}
	}
	images := make([]string, 0, len(names))
	for _, name := range names {
		images = append(images, imageRegistry+"/railgrid-"+name+":"+e.Version)
	}
	return images
}

// prepullImages are the images up pulls into the node ahead of the operator:
// the release's (unless --load-images loads them), Postgres, the custom
// add-ons' and the Studio's tools.
func (e *environment) prepullImages() []string {
	var images []string
	if !e.loadImages {
		images = append(images, e.images()...)
	}
	images = append(images, resources.DefaultPostgresImage)
	for _, name := range e.Addons {
		if custom, ok := customAddons[name]; ok {
			images = append(images, custom.image)
		}
	}
	if e.needsStudioTools() {
		images = append(images, studioSearchImage, studioBrowserImage)
	}
	return images
}

// operatorArgs are helm's arguments that install or update the operator.
func (e *environment) operatorArgs() []string {
	args := []string{"upgrade", "--install", "railgrid-operator", e.chart,
		"--namespace", operatorNamespace, "--create-namespace",
		"--set", "image.tag=" + e.Version, "--wait", "--timeout", installTimeout.String()}
	// A chart of a registry is pulled by its version, which has no "v".
	if strings.HasPrefix(e.chart, "oci://") {
		args = append(args, "--version", strings.TrimPrefix(e.Version, "v"))
	}
	return args
}

func (e *environment) installOperator(ctx context.Context) error {
	if _, err := e.helm(ctx, e.operatorArgs()...); err != nil {
		return fmt.Errorf("installing railgrid-operator %s: %w", e.Version, err)
	}
	return nil
}

// pruneAddons deletes what an earlier run applied and this one does not: the
// add-ons left out of --addons, the runtime cluster when no add-on acts on
// one, and the Studio's tools without agents.
func (e *environment) pruneAddons(ctx context.Context) error {
	out, err := e.kubectl(ctx, nil, "-n", platformNamespace, "get", "platformaddons.operator.railgrid.ai",
		"-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return err
	}
	for _, name := range strings.Fields(string(out)) {
		if slices.Contains(e.Addons, name) {
			continue
		}
		e.ui.note("removing the %s add-on, which --addons leaves out", name)
		if _, err := e.kubectl(ctx, nil, "-n", platformNamespace, "delete", "platformaddon.operator.railgrid.ai", name, "--wait=false"); err != nil {
			return err
		}
	}
	if !e.needsRuntimeCluster() {
		if _, err := e.kubectl(ctx, nil, "-n", platformNamespace, "delete", "runtimecluster.operator.railgrid.ai", runtimeClusterName,
			"--ignore-not-found", "--wait=false"); err != nil {
			return err
		}
	}
	if !e.needsStudioTools() {
		if _, err := e.kubectl(ctx, nil, "delete", "namespace", studioNamespace, "--ignore-not-found", "--wait=false"); err != nil {
			return err
		}
	}
	return nil
}

// releaseVersion says whether v names a release, whose images and chart are
// published: v<major>.<minor>.<patch>, maybe with a pre-release, and not a
// build of a commit after one (git describe's -<n>-g<sha>) or a dirty tree.
func releaseVersion(v string) bool {
	if !strings.HasPrefix(v, "v") || strings.Contains(v, "-dirty") {
		return false
	}
	parts := strings.Split(v, "-")
	if len(parts) >= 3 && strings.HasPrefix(parts[len(parts)-1], "g") {
		return false
	}
	return strings.Count(parts[0], ".") == 2
}

// latestRelease asks GitHub for the latest release of railgrid: what a
// development build of this command runs when --version does not say.
func latestRelease(ctx context.Context, url string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "railgrid-cli")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", url, resp.Status)
	}
	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return "", err
	}
	if !releaseVersion(release.TagName) {
		return "", fmt.Errorf("the latest release is called %q", release.TagName)
	}
	return release.TagName, nil
}
