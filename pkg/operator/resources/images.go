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
	"fmt"
	"strings"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// Components the operator deploys from the Platform's release. An add-on's
// component is its name.
const (
	ComponentHub = "hub"
	ComponentDex = "dex"

	// ComponentPostgres and ComponentKCP label the objects of the managed
	// Postgres and of kcp. Neither is an image of the release: Postgres is
	// PostgresImage and kcp is kcp-operator's, or KCPImage.
	ComponentPostgres = "postgres"
	ComponentKCP      = "kcp"
)

// DefaultPostgresImage is spec.database.managed.image's default. The API
// server applies it; it is repeated here for a Platform that did not pass
// through one, and for one whose database is external.
const DefaultPostgresImage = "postgres:17"

// imagePrefix is what every image of a release is called before its
// component: ghcr.io/railgrid/railgrid-hub, railgrid-edges, railgrid-dex.
const imagePrefix = "railgrid-"

// Image is the image of a component of the Platform's release:
// spec.images[component] when set, otherwise
// <spec.imageRegistry>/railgrid-<component>:<spec.version>.
//
// The two components that are not images of the release never get a name of
// that form, which no registry has: ComponentPostgres is PostgresImage, and
// ComponentKCP is spec.images["kcp"] or empty, for kcp-operator's own choice.
func Image(platform *operatorv1alpha1.Platform, component string) string {
	switch component {
	case ComponentPostgres:
		return PostgresImage(platform)
	case ComponentKCP:
		return platform.Spec.Images[ComponentKCP]
	}
	if image := platform.Spec.Images[component]; image != "" {
		return image
	}
	registry := platform.Spec.ImageRegistry
	if registry == "" {
		registry = DefaultImageRegistry
	}
	return registry + "/" + imagePrefix + component + ":" + platform.Spec.Version
}

// DefaultImageRegistry is spec.imageRegistry's default. The API server
// applies it; it is repeated here for a Platform that did not pass through
// one, as in a unit test.
const DefaultImageRegistry = "ghcr.io/railgrid"

// AddonImage is the image of an add-on: its own spec.image when set,
// otherwise the Platform's image for the component named after the add-on.
func AddonImage(platform *operatorv1alpha1.Platform, addon *operatorv1alpha1.PlatformAddon) string {
	if addon.Spec.Image != "" {
		return addon.Spec.Image
	}
	return Image(platform, addon.Name)
}

// PostgresImage is the Postgres image of the Platform: the one the managed
// server runs, and the one the Job that creates an add-on's database runs
// psql from, so that the client is the server's version. It is
// spec.images["postgres"] when set, otherwise spec.database.managed.image,
// otherwise DefaultPostgresImage, which is also what an external database
// gets its client from.
func PostgresImage(platform *operatorv1alpha1.Platform) string {
	if image := platform.Spec.Images[ComponentPostgres]; image != "" {
		return image
	}
	if managed := platform.Spec.Database.Managed; managed != nil && managed.Image != "" {
		return managed.Image
	}
	return DefaultPostgresImage
}

// KCPImage is spec.images["kcp"] in the two parts kcp-operator takes an image
// in. set is false when the spec names none, and kcp-operator then runs the
// kcp release it supports. An image named by digest, or without a tag, cannot
// be written as a repository and a tag and is an error.
func KCPImage(platform *operatorv1alpha1.Platform) (repository, tag string, set bool, err error) {
	image := platform.Spec.Images[ComponentKCP]
	if image == "" {
		return "", "", false, nil
	}
	if strings.Contains(image, "@") {
		return "", "", true, fmt.Errorf("spec.images[%q] is %q: kcp-operator takes a repository and a tag, not a digest", ComponentKCP, image)
	}
	// The tag follows the last colon, unless that colon is a registry's port.
	at := strings.LastIndex(image, ":")
	if at <= 0 || at == len(image)-1 || strings.Contains(image[at:], "/") {
		return "", "", true, fmt.Errorf("spec.images[%q] is %q: it must be <repository>:<tag>", ComponentKCP, image)
	}
	return image[:at], image[at+1:], true, nil
}
