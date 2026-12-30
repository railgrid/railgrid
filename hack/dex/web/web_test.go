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

package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

func TestEmbeddedRailgridWebAssetsKeepOIDCFrontendContract(t *testing.T) {
	assets := FS()
	for _, path := range []string{
		"static/main.css",
		"static/railgrid-mark.svg",
		"static/fonts/instrument-sans-latin-wght-normal.woff2",
		"static/fonts/archivo-latin-wdth-normal.woff2",
		"static/fonts/ibm-plex-mono-latin-400-normal.woff2",
		"static/fonts/ibm-plex-mono-latin-600-normal.woff2",
		"static/fonts/ibm-plex-mono-latin-700-normal.woff2",
		"static/fonts/LICENSE-instrument-sans.txt",
		"static/fonts/LICENSE-archivo.txt",
		"static/fonts/LICENSE-ibm-plex-mono.txt",
		"static/img/google-icon.svg",
		"templates/header.html",
		"templates/login.html",
		"templates/password.html",
		"templates/approval.html",
		"templates/device.html",
		"templates/device_success.html",
		"templates/error.html",
		"templates/oob.html",
		"templates/footer.html",
		"themes/dark/styles.css",
		"themes/light/styles.css",
	} {
		if _, err := fs.ReadFile(assets, path); err != nil {
			t.Fatalf("embedded asset %q is unavailable: %v", path, err)
		}
	}

	header := readEmbedded(t, assets, "templates/header.html")
	if !strings.Contains(header, "<title>Railgrid — Sign in</title>") ||
		!strings.Contains(header, "Sign in to Railgrid securely") ||
		!strings.Contains(header, `static/railgrid-mark.svg`) ||
		!strings.Contains(header, `<html lang="en">`) ||
		!strings.Contains(header, `<main class="dex-container">`) ||
		!strings.Contains(header, `class="brand-mark"`) ||
		!strings.Contains(header, `class="brand-divider"`) {
		t.Fatalf("header lost Railgrid title, description, main landmark, mark, or divider: %s", header)
	}
	errorPage := readEmbedded(t, assets, "templates/error.html")
	if !strings.Contains(errorPage, `class="dex-well dex-error-box" role="alert"`) {
		t.Fatalf("error page lost alert role: %s", errorPage)
	}
	deviceSuccess := readEmbedded(t, assets, "templates/device_success.html")
	if !strings.Contains(deviceSuccess, `dex-emblem--success`) || !strings.Contains(deviceSuccess, `You can safely close this tab.`) {
		t.Fatalf("device success missing emerald emblem or close-tab footnote: %s", deviceSuccess)
	}
	mark := readEmbedded(t, assets, "static/railgrid-mark.svg")
	if !strings.Contains(mark, `viewBox="0 0 24 24"`) ||
		!strings.Contains(mark, `d="M21 16V8a2 2 0 0 0-1-1.73`) ||
		strings.Contains(mark, `M8 7v18`) {
		t.Fatalf("Railgrid mark is not the canonical Lucide Hexagon: %s", mark)
	}

	login := readEmbedded(t, assets, "templates/login.html")
	if !strings.Contains(login, "Sign in with {{ $c.Name }}") || strings.Contains(login, "Continue with") {
		t.Fatalf("connector action copy is not Railgrid sign-in copy: %s", login)
	}
	if !strings.Contains(login, `data-connector-id="{{ $c.ID }}"`) ||
		!strings.Contains(login, `class="last-used-badge" hidden`) ||
		!strings.Contains(login, `railgrid:last-auth-connector`) {
		t.Fatalf("login template lost last-used connector hooks: %s", login)
	}
	password := readEmbedded(t, assets, "templates/password.html")
	if !strings.Contains(password, "Sign in with Railgrid") ||
		strings.Contains(password, "tabindex=") ||
		!strings.Contains(password, `aria-describedby="login-error"`) ||
		!strings.Contains(password, `aria-errormessage="login-error"`) ||
		!strings.Contains(password, `role="alert"`) {
		t.Fatalf("password action does not identify Railgrid: %s", password)
	}
	device := readEmbedded(t, assets, "templates/device.html")
	if strings.Contains(device, "tabindex=") ||
		!strings.Contains(device, "Verify code") ||
		!strings.Contains(device, `aria-describedby="login-error code-hint"`) ||
		!strings.Contains(device, `role="alert"`) {
		t.Fatalf("device form lost native order, error association, or action copy: %s", device)
	}

	var pages strings.Builder
	var templatePages strings.Builder
	for _, path := range []string{
		"templates/header.html",
		"templates/login.html",
		"templates/password.html",
		"templates/approval.html",
		"templates/device.html",
		"templates/device_success.html",
		"templates/error.html",
		"templates/oob.html",
		"static/main.css",
		"themes/dark/styles.css",
		"themes/light/styles.css",
	} {
		content := readEmbedded(t, assets, path)
		pages.WriteString(content)
		if strings.HasPrefix(path, "templates/") {
			templatePages.WriteString(content)
		}
	}
	content := pages.String()
	css := readEmbedded(t, assets, "static/main.css")
	for _, want := range []string{
		"--railgrid-surface: #f1f1f6",
		"--railgrid-accent: #6b48e8",
		"--railgrid-text-secondary: #454866",
		"--railgrid-on-accent: #ffffff",
		"@media (prefers-color-scheme: dark)",
		"--railgrid-text-secondary: #a7a9c2",
		"--railgrid-text-muted: #8587a1",
		"--railgrid-on-accent: #0a0b12",
		".theme-btn-provider.has-last-used",
		".last-used-badge",
		"border-radius: 3px;",
		"border-radius: 4px;",
		"border-radius: 6px;",
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("Dex stylesheet is missing canonical theme token %q", want)
		}
	}
	if strings.Contains(css, "border-radius: 9999px") || strings.Contains(css, "border-radius: 8px") || strings.Contains(css, "border-radius: 10px") {
		t.Fatalf("Dex stylesheet must use main Console sharp radii (3px/4px/6px), not pill/8px/10px")
	}
	for _, forbiddenCSS := range []string{
		"body::before",
		"#565975",
		"#8a8ca6",
		"linear-gradient(90deg",
		"radial-gradient(",
	} {
		if strings.Contains(css, forbiddenCSS) {
			t.Fatalf("Dex stylesheet contains removed/stale rule %q", forbiddenCSS)
		}
	}
	for _, selector := range []string{".theme-form-label", ".dex-footer-text"} {
		idx := strings.Index(css, selector+" {")
		if idx < 0 {
			t.Fatalf("Dex stylesheet missing selector %q", selector)
		}
		blockEnd := strings.Index(css[idx:], "}")
		block := css[idx : idx+blockEnd]
		if !strings.Contains(block, "font-family: var(--railgrid-font-sans)") || strings.Contains(block, "font-mono") {
			t.Fatalf("Dex selector %q must use sans font, got: %s", selector, block)
		}
	}
	for _, forbidden := range []string{
		"fonts.googleapis.com",
		"fonts.gstatic.com",
		"preconnect",
		"@import",
		"Continue with",
	} {
		if strings.Contains(strings.ToLower(content), strings.ToLower(forbidden)) {
			t.Fatalf("embedded Dex overlay contains forbidden upstream/dependency text %q", forbidden)
		}
	}

	for _, localFont := range []string{
		`url("./fonts/instrument-sans-latin-wght-normal.woff2")`,
		`url("./fonts/archivo-latin-wdth-normal.woff2")`,
		`url("./fonts/ibm-plex-mono-latin-400-normal.woff2")`,
		`url("./fonts/ibm-plex-mono-latin-600-normal.woff2")`,
		`url("./fonts/ibm-plex-mono-latin-700-normal.woff2")`,
	} {
		if !strings.Contains(content, localFont) {
			t.Fatalf("embedded Dex overlay does not load local design-system font %q", localFont)
		}
	}

	// Ignore class names and template attributes when checking user-visible
	// copy: Dex's template contract necessarily retains dex-* selectors.
	visible := stripMarkupAndTemplateActions(templatePages.String())
	if strings.Contains(strings.ToLower(visible), "dex") {
		t.Fatalf("embedded page copy exposes upstream Dex branding: %q", visible)
	}
	if strings.Contains(visible, "railgrid terms") {
		t.Fatalf("embedded page copy uses lowercase Railgrid branding: %q", visible)
	}
}

func readEmbedded(t *testing.T, assets fs.FS, path string) string {
	t.Helper()
	data, err := fs.ReadFile(assets, path)
	if err != nil {
		t.Fatalf("read embedded asset %q: %v", path, err)
	}
	return string(data)
}

var (
	markupPattern   = regexp.MustCompile(`<[^>]*>`)
	templatePattern = regexp.MustCompile(`\{\{[^}]*\}\}`)
	commentPattern  = regexp.MustCompile(`(?s)/\*.*?\*/`)
)

func stripMarkupAndTemplateActions(content string) string {
	content = commentPattern.ReplaceAllString(content, " ")
	content = markupPattern.ReplaceAllString(content, " ")
	return templatePattern.ReplaceAllString(content, " ")
}
