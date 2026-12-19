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

const devicePageStyles = statuspage.BaseStyles + `
    :root {
      --device-btn-glow: color-mix(in srgb, var(--railgrid-accent) 30%, transparent);
    }
    @media (prefers-color-scheme: light) {
      :root {
        --device-btn-glow: color-mix(in srgb, var(--railgrid-accent) 18%, transparent);
      }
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
    .shell .railgrid-brand-header {
      margin-bottom: 32px;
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
      color: var(--railgrid-text-primary);
    }
    .lead {
      margin: 8px auto 0;
      max-width: 34ch;
      font-size: 14px;
      line-height: 1.45;
      color: var(--railgrid-text-secondary);
      text-wrap: balance;
    }

    code {
      display: inline-block;
      padding: 1px 4px;
      border-radius: 3px;
      background: var(--railgrid-surface-overlay);
      border: 1px solid var(--railgrid-border-subtle);
      color: var(--railgrid-text-primary);
      font-family: var(--railgrid-font-mono);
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
      background: var(--railgrid-danger-subtle);
      border-color: var(--railgrid-danger-border);
      color: var(--railgrid-danger);
    }
    .notice {
      background: var(--railgrid-warning-subtle);
      border-color: var(--railgrid-warning-border);
      color: var(--railgrid-text-primary);
    }
    .notice svg {
      color: var(--railgrid-warning);
    }
    .notice p {
      margin: 0;
    }
    .notice code {
      background: var(--railgrid-surface-raised);
      border-color: var(--railgrid-warning-border);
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
      color: var(--railgrid-text-primary);
    }
    .code-input {
      width: 100%;
      min-height: 48px;
      padding: 10px 14px;
      border: 1px solid var(--railgrid-border-default);
      border-radius: 4px;
      background: var(--railgrid-surface-raised);
      color: var(--railgrid-text-primary);
      caret-color: var(--railgrid-accent);
      box-shadow: var(--railgrid-shadow-card);
      font-family: var(--railgrid-font-mono);
      font-size: 20px;
      font-weight: 600;
      letter-spacing: 0.16em;
      text-align: center;
      text-transform: uppercase;
      font-variant-numeric: tabular-nums;
      transition: border-color 150ms ease, background-color 150ms ease;
    }
    .code-input::placeholder {
      color: var(--railgrid-text-muted);
      font-weight: 400;
      opacity: 1;
    }
    .code-input:hover {
      border-color: var(--railgrid-text-muted);
    }
    .code-input:focus-visible {
      outline: 2px solid var(--railgrid-accent);
      outline-offset: -1px;
      border-color: var(--railgrid-accent);
    }
    .code-input[aria-invalid="true"] {
      border-color: var(--railgrid-danger);
    }
    .code-input[aria-invalid="true"]:focus-visible {
      outline: 2px solid var(--railgrid-danger);
      outline-offset: -1px;
      border-color: var(--railgrid-danger);
    }
    .field-hint {
      margin: 0;
      font-size: 12px;
      color: var(--railgrid-text-muted);
      text-align: center;
    }

    .details {
      margin: 0;
      overflow: hidden;
      border: 1px solid var(--railgrid-border-default);
      border-radius: 6px;
      background: var(--railgrid-surface-raised);
      box-shadow: var(--railgrid-shadow-card);
    }
    .detail-row {
      display: flex;
      flex-wrap: wrap;
      align-items: baseline;
      justify-content: space-between;
      gap: 4px 12px;
      padding: 12px 16px;
      border-top: 1px solid var(--railgrid-border-subtle);
    }
    .detail-row--code {
      flex-direction: column;
      align-items: center;
      gap: 6px;
      padding: 18px 16px;
      border-top: 0;
      background: var(--railgrid-surface-overlay);
      text-align: center;
    }
    .details dt {
      font-size: 12px;
      font-weight: 500;
      color: var(--railgrid-text-secondary);
    }
    .details dd {
      margin: 0;
      color: var(--railgrid-text-primary);
      overflow-wrap: anywhere;
    }
    .code-value {
      font-family: var(--railgrid-font-mono);
      font-size: 22px;
      font-weight: 700;
      letter-spacing: 0.14em;
      line-height: 1.2;
      font-variant-numeric: tabular-nums;
    }
    .mono-value {
      font-family: var(--railgrid-font-mono);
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
      font-family: var(--railgrid-font-sans);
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
      outline: 2px solid var(--railgrid-accent);
      outline-offset: 2px;
    }
    .btn--primary {
      background: var(--railgrid-accent);
      color: var(--railgrid-on-accent);
      box-shadow: 0 0 16px var(--device-btn-glow);
    }
    .btn--primary:hover {
      background: var(--railgrid-accent-hover);
      box-shadow: 0 0 22px var(--device-btn-glow);
    }
    .btn--ghost {
      background: transparent;
      border-color: var(--railgrid-border-default);
      color: var(--railgrid-text-primary);
    }
    .btn--ghost:hover {
      background: var(--railgrid-surface-hover);
      border-color: var(--railgrid-border-default);
    }

    @media (max-width: 480px) {
      .page { padding: 32px 16px; }
      .shell .railgrid-brand-header { margin-bottom: 24px; }
      h1 { font-size: 22px; }
    }
    @media (prefers-reduced-motion: reduce) {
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
      ` + statuspage.BrandHeaderHTML + `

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
      ` + statuspage.BrandHeaderHTML + `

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
