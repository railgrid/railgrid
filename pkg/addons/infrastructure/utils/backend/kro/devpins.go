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

package kro

import (
	"sort"
	"strings"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// A development sandbox's images are pinned. The overlay does not write the
// dev agent and toolchain images into its containers: it writes reserved
// schema fields (RailgridDevAgentImageField, devImageField), whose RGD
// defaults are this release's images. The Instance controller sets them on
// the sandbox's runtime object when it first makes it and keeps them there
// (DevelopmentImagePins), so a platform upgrade changes only the RGD's
// defaults and restarts no running sandbox. A sandbox picks up new images
// when it is made again, or when its pinned image no longer comes from the
// repository the platform is configured with.

// devImageField is the reserved field that carries the image of a
// ${railgrid.devImage.<toolchain>} token: railgridDevImage<Toolchain>, the
// toolchain's dash-separated words capitalized ("addon" is
// railgridDevImageAddon, "add-on" railgridDevImageAddOn).
func devImageField(token string) string {
	toolchain := strings.TrimSuffix(strings.TrimPrefix(token, devImageTokenPrefix), "}")
	var b strings.Builder
	b.WriteString(infrav1alpha1.RailgridDevImageFieldPrefix)
	for _, word := range strings.FieldsFunc(toolchain, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
		b.WriteString(strings.ToUpper(word[:1]))
		b.WriteString(word[1:])
	}
	return b.String()
}

// IsReservedDevImageField reports whether name is one of the reserved
// development image fields, which no Template schema may declare.
func IsReservedDevImageField(name string) bool {
	return infrav1alpha1.IsReservedDevImageField(name)
}

// DevelopmentImagePins is, for a Template with a development block, each
// reserved field that pins one of its sandbox's images, and the image a
// sandbox made now gets: the dev agent and each component's toolchain. An
// image this build has no value for is left out (the Template's setup fails
// on it, see applyDevOverlay). Nil for a Template without a development
// block.
func DevelopmentImagePins(tmpl *infrav1alpha1.Template) map[string]string {
	if tmpl == nil || tmpl.Spec.Development == nil {
		return nil
	}
	tokens := devImageTokens()
	out := map[string]string{}
	if image := tokens[devAgentImageToken]; image != "" {
		out[infrav1alpha1.RailgridDevAgentImageField] = image
	}
	for _, comp := range tmpl.Spec.Development.Components {
		if image := tokens[comp.DevImage]; image != "" {
			out[devImageField(comp.DevImage)] = image
		}
	}
	return out
}

// PinnedImage is the image a sandbox keeps for one pinned field: pinned (its
// runtime object's value) while it comes from the repository current (this
// release's image) does; current when there is no pin yet, or when the
// platform now takes that image from elsewhere. With no current image (a
// build that is not a release, its env unset) the pin is kept.
func PinnedImage(pinned, current string) string {
	pinned, current = strings.TrimSpace(pinned), strings.TrimSpace(current)
	switch {
	case pinned == "":
		return current
	case current == "":
		return pinned
	case imageRepository(pinned) != imageRepository(current):
		return current
	}
	return pinned
}

// imageRepository is ref without its tag or digest.
func imageRepository(ref string) string {
	if at := strings.Index(ref, "@"); at >= 0 {
		ref = ref[:at]
	}
	if colon := strings.LastIndex(ref, ":"); colon > strings.LastIndex(ref, "/") {
		ref = ref[:colon]
	}
	return ref
}

// sortedKeys is m's keys in order, for a stable RGD.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
