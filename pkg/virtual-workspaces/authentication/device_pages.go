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

package authentication

import (
	"html/template"
	"net/http"

	"github.com/railgrid/railgrid/pkg/addons/sdk/statuspage"
)

type deviceCodePageData struct {
	Error string
}

type deviceConfirmPageData struct {
	Code         string
	DisplayCode  string
	Network      string
	StartedAt    string
	Confirmation string
	CancelURL    string
}

const devicePageStyles = `
    :root {
      color-scheme: light dark;
      --color-surface: #f1f1f6;
      --color-surface-raised: #ffffff;
      --color-surface-overlay: #eaeaf2;
      --color-surface-hover: #e3e3ee;
      --color-border-subtle: #e7e6f1;
      --color-border-default: #dfdeeb;
      --color-accent: #6b48e8;
      --color-accent-hover: #5a38d6;
      --color-accent-subtle: rgba(107, 72, 232, 0.1);
      --color-accent-glow: rgba(107, 72, 232, 0.18);
      --color-text-primary: #14152a;
      --color-text-secondary: #565975;
      --color-text-muted: #60637b;
      --color-on-accent: #ffffff;
      --color-warning: #8f5500;
      --color-warning-subtle: #fdf2e0;
      --color-warning-border: rgba(143, 85, 0, 0.22);
      --color-danger: #b22a32;
      --color-danger-subtle: #fcebec;
      --color-danger-border: rgba(178, 42, 50, 0.24);
      --shadow-card: 0 1px 2px rgba(20, 21, 42, 0.05);
      --font-sans: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
      --font-mono: ui-monospace, "SFMono-Regular", Menlo, Monaco, Consolas, monospace;
    }

    @media (prefers-color-scheme: dark) {
      :root {
        --color-surface: #0a0b12;
        --color-surface-raised: #111320;
        --color-surface-overlay: #171927;
        --color-surface-hover: #1e2033;
        --color-border-subtle: rgba(255, 255, 255, 0.07);
        --color-border-default: rgba(255, 255, 255, 0.11);
        --color-accent: #8b6bff;
        --color-accent-hover: #a18aff;
        --color-accent-subtle: rgba(139, 107, 255, 0.14);
        --color-accent-glow: rgba(139, 107, 255, 0.3);
        --color-text-primary: #e9e9f2;
        --color-text-secondary: #8a8ca6;
        --color-text-muted: #8587a1;
        --color-on-accent: #0a0b12;
        --color-warning: #f0a63a;
        --color-warning-subtle: rgba(240, 166, 58, 0.12);
        --color-warning-border: rgba(240, 166, 58, 0.28);
        --color-danger: #ff5d5d;
        --color-danger-subtle: rgba(255, 93, 93, 0.12);
        --color-danger-border: rgba(255, 93, 93, 0.28);
        --shadow-card: 0 1px 2px rgba(10, 11, 18, 0.40);
      }
    }

    *, *::before, *::after { box-sizing: border-box; }
    html, body { min-height: 100%; }
    body {
      min-width: 320px;
      margin: 0;
      background: var(--color-surface);
      color: var(--color-text-primary);
      font-family: var(--font-sans);
      font-size: 16px;
      line-height: 1.5;
      accent-color: var(--color-accent);
      -webkit-font-smoothing: antialiased;
    }
    ::selection {
      background: var(--color-accent-subtle);
      color: var(--color-text-primary);
    }

    .page {
      min-height: 100vh;
      min-height: 100dvh;
      display: grid;
      place-items: center;
      padding: 48px 24px;
    }
    .shell {
      width: 100%;
      max-width: 25rem;
    }

    .brand-block {
      margin-bottom: 32px;
      text-align: center;
    }
    .brand {
      display: inline-flex;
      align-items: center;
      gap: 10px;
      color: var(--color-text-primary);
    }
    .brand-mark {
      width: 28px;
      height: 28px;
      flex: 0 0 28px;
      color: var(--color-accent);
    }
    .brand-wordmark {
      font-size: 22px;
      font-weight: 700;
      letter-spacing: 0.08em;
      line-height: 1;
      text-transform: uppercase;
    }
    .brand-rails {
      width: 64px;
      height: 8px;
      margin: 16px auto 0;
      border-top: 1px solid var(--color-border-default);
      border-bottom: 1px solid var(--color-border-default);
    }

    .intro {
      text-align: center;
    }
    h1 {
      margin: 0;
      font-size: 24px;
      font-weight: 600;
      letter-spacing: -0.02em;
      line-height: 1.25;
      color: var(--color-text-primary);
    }
    .lead {
      margin: 8px auto 0;
      max-width: 34ch;
      font-size: 14px;
      line-height: 1.45;
      color: var(--color-text-secondary);
      text-wrap: balance;
    }

    code {
      display: inline-block;
      padding: 1px 4px;
      border-radius: 3px;
      background: var(--color-surface-overlay);
      border: 1px solid var(--color-border-subtle);
      color: var(--color-text-primary);
      font-family: var(--font-mono);
      font-size: 0.875em;
      line-height: 1.35;
      white-space: nowrap;
    }

    .content {
      margin-top: 24px;
      display: flex;
      flex-direction: column;
      gap: 16px;
    }

    .alert,
    .notice {
      display: flex;
      align-items: flex-start;
      gap: 10px;
      padding: 12px;
      border-radius: 4px;
      border: 1px solid transparent;
      font-size: 13px;
      line-height: 1.45;
    }
    .alert svg,
    .notice svg {
      width: 16px;
      height: 16px;
      flex: 0 0 16px;
      margin-top: 2px;
    }
    .alert--danger {
      background: var(--color-danger-subtle);
      border-color: var(--color-danger-border);
      color: var(--color-danger);
    }
    .notice {
      background: var(--color-warning-subtle);
      border-color: var(--color-warning-border);
      color: var(--color-text-primary);
    }
    .notice svg {
      color: var(--color-warning);
    }
    .notice p {
      margin: 0;
    }
    .notice code {
      background: var(--color-surface-raised);
      border-color: var(--color-warning-border);
    }

    .form {
      display: flex;
      flex-direction: column;
      gap: 16px;
    }
    .field {
      display: flex;
      flex-direction: column;
      gap: 6px;
    }
    label {
      font-size: 13px;
      font-weight: 500;
      color: var(--color-text-primary);
    }
    .code-input {
      width: 100%;
      min-height: 48px;
      padding: 10px 14px;
      border: 1px solid var(--color-border-default);
      border-radius: 4px;
      background: var(--color-surface-raised);
      color: var(--color-text-primary);
      caret-color: var(--color-accent);
      box-shadow: var(--shadow-card);
      font-family: var(--font-mono);
      font-size: 20px;
      font-weight: 600;
      letter-spacing: 0.16em;
      text-align: center;
      text-transform: uppercase;
      font-variant-numeric: tabular-nums;
      transition: border-color 150ms ease, background-color 150ms ease;
    }
    .code-input::placeholder {
      color: var(--color-text-muted);
      font-weight: 400;
      opacity: 1;
    }
    .code-input:hover {
      border-color: var(--color-text-muted);
    }
    .code-input:focus-visible {
      outline: 2px solid var(--color-accent);
      outline-offset: -1px;
      border-color: var(--color-accent);
    }
    .code-input[aria-invalid="true"] {
      border-color: var(--color-danger);
    }
    .code-input[aria-invalid="true"]:focus-visible {
      outline: 2px solid var(--color-danger);
      outline-offset: -1px;
      border-color: var(--color-danger);
    }
    .field-hint {
      margin: 0;
      font-size: 12px;
      color: var(--color-text-muted);
      text-align: center;
    }

    .details {
      margin: 0;
      overflow: hidden;
      border: 1px solid var(--color-border-default);
      border-radius: 6px;
      background: var(--color-surface-raised);
      box-shadow: var(--shadow-card);
    }
    .detail-row {
      display: flex;
      flex-wrap: wrap;
      align-items: baseline;
      justify-content: space-between;
      gap: 4px 12px;
      padding: 12px 16px;
      border-top: 1px solid var(--color-border-subtle);
    }
    .detail-row--code {
      flex-direction: column;
      align-items: center;
      gap: 6px;
      padding: 18px 16px;
      border-top: 0;
      background: var(--color-surface-overlay);
      text-align: center;
    }
    .details dt {
      font-size: 12px;
      font-weight: 500;
      color: var(--color-text-secondary);
    }
    .details dd {
      margin: 0;
      color: var(--color-text-primary);
      overflow-wrap: anywhere;
    }
    .code-value {
      font-family: var(--font-mono);
      font-size: 22px;
      font-weight: 700;
      letter-spacing: 0.14em;
      line-height: 1.2;
      font-variant-numeric: tabular-nums;
    }
    .mono-value {
      font-family: var(--font-mono);
      font-size: 13px;
      font-variant-numeric: tabular-nums;
    }

    .actions {
      display: flex;
      flex-direction: column;
      gap: 10px;
    }
    .btn {
      display: inline-flex;
      width: 100%;
      min-height: 44px;
      align-items: center;
      justify-content: center;
      gap: 8px;
      padding: 10px 16px;
      border: 1px solid transparent;
      border-radius: 4px;
      font-family: var(--font-sans);
      font-size: 14px;
      font-weight: 600;
      line-height: 1.2;
      text-decoration: none;
      cursor: pointer;
      transition: background-color 150ms ease, border-color 150ms ease, color 150ms ease, box-shadow 150ms ease;
    }
    .btn:active {
      transform: translateY(1px);
    }
    .btn:focus-visible {
      outline: 2px solid var(--color-accent);
      outline-offset: 2px;
    }
    .btn--primary {
      background: var(--color-accent);
      color: var(--color-on-accent);
      box-shadow: 0 0 16px var(--color-accent-glow);
    }
    .btn--primary:hover {
      background: var(--color-accent-hover);
      box-shadow: 0 0 22px var(--color-accent-glow);
    }
    .btn--ghost {
      background: transparent;
      border-color: var(--color-border-default);
      color: var(--color-text-primary);
    }
    .btn--ghost:hover {
      background: var(--color-surface-hover);
      border-color: var(--color-border-default);
    }

    @media (max-width: 480px) {
      .page { padding: 32px 16px; }
      .brand-block { margin-bottom: 24px; }
      h1 { font-size: 22px; }
    }
    @media (prefers-reduced-motion: reduce) {
      *, *::before, *::after {
        animation-duration: 0.01ms !important;
        transition-duration: 0.01ms !important;
      }
      .btn:active {
        transform: none;
      }
    }
    @media (forced-colors: active) {
      .btn--primary {
        border-color: ButtonText;
        box-shadow: none;
      }
      .code-input:focus-visible,
      .btn:focus-visible {
        outline: 2px solid Highlight;
        outline-offset: 2px;
        box-shadow: none;
      }
    }
`

var deviceCodePage = template.Must(template.New("device-code").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Sign in to Railgrid CLI</title>
  <style>` + devicePageStyles + `</style>
</head>
<body>
  <main class="page">
    <div class="shell">
      <div class="brand-block">
        <div class="brand" aria-label="Railgrid">
          <svg class="brand-mark" viewBox="0 0 24 24" width="28" height="28" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
            <path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"/>
          </svg>
          <span class="brand-wordmark">RAILGRID</span>
        </div>
        <div class="brand-rails" aria-hidden="true"></div>
      </div>

      <div class="intro">
        <h1>Sign in to Railgrid CLI</h1>
        <p class="lead">Enter the code shown in the terminal where you ran <code>railgrid login --device</code>.</p>
      </div>

      <div class="content">
        {{if .Error}}
        <div id="code-error" class="alert alert--danger" role="alert" aria-live="assertive">
          <svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
            <circle cx="12" cy="12" r="10"/>
            <line x1="12" y1="8" x2="12" y2="12"/>
            <line x1="12" y1="16" x2="12.01" y2="16"/>
          </svg>
          <span>{{.Error}}</span>
        </div>
        {{end}}

        <form class="form" method="post">
          <div class="field">
            <label for="user_code">Device code</label>
            <input id="user_code" name="user_code" type="text" class="code-input" placeholder="XXXX XXXX" autocapitalize="characters" autocorrect="off" spellcheck="false" autocomplete="off" maxlength="16" enterkeyhint="go" autofocus required{{if .Error}} aria-invalid="true" aria-describedby="code-error code-hint"{{else}} aria-describedby="code-hint"{{end}}>
            <p id="code-hint" class="field-hint">Hyphens, spaces, and letter case are optional.</p>
          </div>
          <button type="submit" class="btn btn--primary">Continue</button>
        </form>
      </div>
    </div>
  </main>
</body>
</html>`))

var deviceConfirmPage = template.Must(template.New("device-confirm").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Confirm Railgrid CLI sign-in</title>
  <style>` + devicePageStyles + `</style>
</head>
<body>
  <main class="page">
    <div class="shell">
      <div class="brand-block">
        <div class="brand" aria-label="Railgrid">
          <svg class="brand-mark" viewBox="0 0 24 24" width="28" height="28" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
            <path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"/>
          </svg>
          <span class="brand-wordmark">RAILGRID</span>
        </div>
        <div class="brand-rails" aria-hidden="true"></div>
      </div>

      <div class="intro">
        <h1>Confirm Railgrid CLI sign-in</h1>
        <p class="lead">Approving gives the CLI that requested this code access to Railgrid as you.</p>
      </div>

      <div class="content">
        <dl class="details">
          <div class="detail-row detail-row--code">
            <dt>Device code</dt>
            <dd class="code-value">{{.DisplayCode}}</dd>
          </div>
          <div class="detail-row">
            <dt>Request network</dt>
            <dd class="mono-value">{{.Network}}</dd>
          </div>
          <div class="detail-row">
            <dt>Requested at</dt>
            <dd class="mono-value">{{.StartedAt}}</dd>
          </div>
        </dl>

        <div class="notice">
          <svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
            <path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z"/>
            <path d="M12 8v4"/>
            <path d="M12 16h.01"/>
          </svg>
          <p>Continue only if you ran <code>railgrid login --device</code> yourself and the code matches your terminal. If someone sent you the code, cancel.</p>
        </div>

        <form class="actions" method="post">
          <input type="hidden" name="user_code" value="{{.Code}}">
          <input type="hidden" name="confirmation" value="{{.Confirmation}}">
          <button type="submit" name="confirm" value="1" class="btn btn--primary">Approve CLI sign-in</button>
          <a href="{{.CancelURL}}" class="btn btn--ghost">Cancel</a>
        </form>
      </div>
    </div>
  </main>
</body>
</html>`))

func renderDeviceCodePage(w http.ResponseWriter, status int, errMsg string) {
	deviceBrowserHeaders(w)
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	_ = deviceCodePage.Execute(w, deviceCodePageData{Error: errMsg})
}

func renderDeviceConfirmPage(w http.ResponseWriter, data deviceConfirmPageData) {
	deviceBrowserHeaders(w)
	_ = deviceConfirmPage.Execute(w, data)
}

func renderDeviceStatusError(w http.ResponseWriter, status int, heading, message string) {
	deviceBrowserHeaders(w)
	w.WriteHeader(status)
	_ = statuspage.Render(w, statuspage.Page{
		Title:   heading,
		Heading: heading,
		Message: message,
		State:   statuspage.Error,
	})
}
