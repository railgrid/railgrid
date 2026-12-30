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
	"os"
	"path/filepath"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

func TestSVGLogo(t *testing.T) {
	if got := SVGLogo(""); got != "" {
		t.Fatalf("SVGLogo empty = %q, want empty", got)
	}
	if got := SVGLogo("   \n\t  "); got != "" {
		t.Fatalf("SVGLogo whitespace = %q, want empty", got)
	}

	raw := "\n  <svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 24 24\"><circle cx=\"12\" cy=\"12\" r=\"10\"/></svg>  \n"
	wantSVG := strings.TrimSpace(raw)
	got := SVGLogo(raw)
	const prefix = "data:image/svg+xml;base64,"
	if !strings.HasPrefix(got, prefix) {
		t.Fatalf("SVGLogo prefix mismatch: %q", got)
	}
	if strings.ContainsAny(got, "\r\n") {
		t.Fatalf("SVGLogo contains newline: %q", got)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(got, prefix))
	if err != nil {
		t.Fatalf("base64 decode failed: %v", err)
	}
	if string(decoded) != wantSVG {
		t.Fatalf("decoded SVG = %q, want %q", string(decoded), wantSVG)
	}
	a := widgetsAddon(nil)
	a.Spec.Logo = got
	if err := a.validate(); err != nil {
		t.Fatalf("Addon.validate rejected SVGLogo output: %v", err)
	}
}

func TestValidateLogo(t *testing.T) {
	valid := []struct {
		name string
		logo string
	}{
		{"empty", ""},
		{"svg helper", SVGLogo(`<svg viewBox="0 0 24 24"></svg>`)},
		{"png", "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("png-bytes"))},
		{"jpeg", "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte("jpeg-bytes"))},
		{"webp", "data:image/webp;base64," + base64.StdEncoding.EncodeToString([]byte("webp-bytes"))},
	}
	for _, tc := range valid {
		t.Run("accepts "+tc.name, func(t *testing.T) {
			a := widgetsAddon(nil)
			a.Spec.Logo = tc.logo
			if err := a.validate(); err != nil {
				t.Fatalf("Addon.validate(%s) = %v, want nil", tc.name, err)
			}
		})
	}

	invalid := []struct {
		name string
		logo string
	}{
		{"raw svg", `<svg viewBox="0 0 24 24"></svg>`},
		{"https url", "https://example.com/logo.svg"},
		{"newline in base64", "data:image/svg+xml;base64,PHN2\nZz4="},
		{"whitespace in base64", "data:image/svg+xml;base64,PHN2 Zz4="},
		{"invalid base64 payload", "data:image/png;base64,abc"},
		{"unsupported mime", "data:image/gif;base64,R0lGODlhAQABAAAAACw="},
		{"too large", "data:image/png;base64," + strings.Repeat("A", extensionsv1alpha1.LogoMaxLength)},
	}
	for _, tc := range invalid {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			a := widgetsAddon(nil)
			a.Spec.Logo = tc.logo
			if err := a.validate(); err == nil {
				t.Fatalf("Addon.validate(%s) = nil, want error", tc.name)
			}
		})
	}
}

func TestLogoValidationMatchesCRD(t *testing.T) {
	crdPath := filepath.Join("..", "..", "..", "..", "config", "crds", "extensions.railgrid.ai_addons.yaml")
	raw, err := os.ReadFile(crdPath)
	if err != nil {
		t.Fatalf("read %s: %v", crdPath, err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatalf("unmarshal %s: %v", crdPath, err)
	}
	found := false
	for _, version := range crd.Spec.Versions {
		if !version.Served || version.Schema == nil || version.Schema.OpenAPIV3Schema == nil {
			continue
		}
		specSchema, ok := version.Schema.OpenAPIV3Schema.Properties["spec"]
		if !ok {
			continue
		}
		logoSchema, ok := specSchema.Properties["logo"]
		if !ok {
			continue
		}
		found = true
		if logoSchema.MaxLength == nil || *logoSchema.MaxLength != extensionsv1alpha1.LogoMaxLength {
			t.Errorf("version %s logo maxLength = %v, want %d", version.Name, logoSchema.MaxLength, extensionsv1alpha1.LogoMaxLength)
		}
		if logoSchema.Pattern != extensionsv1alpha1.LogoPattern {
			t.Errorf("version %s logo pattern = %q, want %q", version.Name, logoSchema.Pattern, extensionsv1alpha1.LogoPattern)
		}
	}
	if !found {
		t.Fatalf("no served version in %s defines spec.properties.logo", crdPath)
	}
}
