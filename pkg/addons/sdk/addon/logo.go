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

package addon

import (
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

var logoPattern = regexp.MustCompile(extensionsv1alpha1.LogoPattern)

// SVGLogo encodes an inline SVG as a data URI suitable for Addon.Spec.Logo.
// Leading and trailing whitespace is trimmed; an empty input returns "".
//
// The Console renders inline SVG logos as monochrome CSS masks in the active
// theme's accent color (text-accent), so a 24x24 stroke-only SVG (fill="none"
// stroke="#8b6bff" stroke-width="2" stroke-linecap="round"
// stroke-linejoin="round") matches Railgrid's built-in add-ons.
func SVGLogo(svg string) string {
	trimmed := strings.TrimSpace(svg)
	if trimmed == "" {
		return ""
	}
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(trimmed))
}

func validateLogo(logo string) error {
	if logo == "" {
		return nil
	}
	if len(logo) > extensionsv1alpha1.LogoMaxLength {
		return fmt.Errorf("Spec.Logo exceeds %d bytes", extensionsv1alpha1.LogoMaxLength)
	}
	if !logoPattern.MatchString(logo) {
		return errors.New("Spec.Logo must be a data:image/(png|jpeg|webp|svg+xml);base64,... URI (use addon.SVGLogo for inline SVG)")
	}
	_, payload, _ := strings.Cut(logo, ",")
	if _, err := base64.StdEncoding.DecodeString(payload); err != nil {
		return fmt.Errorf("Spec.Logo has invalid base64 payload: %w", err)
	}
	return nil
}
