// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package statuspage renders small, self-contained Railgrid status documents for
// browser flows that finish outside the portal shell.
package statuspage

import (
	"html/template"
	"io"
)

// State controls the semantic status role and the status color used by the
// page. Callers should select Error when the document reports a failed action.
type State string

const (
	// Success is a completed action.
	Success State = "success"
	// Error is a failed action that needs the user's attention.
	Error State = "error"
)

// BaseStyles defines Railgrid's shared Violet Circuit color tokens (dark base
// with light override via prefers-color-scheme), document reset, brand header
// layout, and reduced-motion rule. Standalone auth/status HTML pages should
// embed this block instead of duplicating palette definitions.
const BaseStyles = `
    :root {
      color-scheme: dark light;
      --railgrid-surface: #0a0b12;
      --railgrid-surface-raised: #111320;
      --railgrid-surface-overlay: #171927;
      --railgrid-surface-hover: #1e2033;
      --railgrid-border-subtle: rgba(255, 255, 255, 0.07);
      --railgrid-border-default: rgba(255, 255, 255, 0.11);
      --railgrid-accent: #8b6bff;
      --railgrid-accent-hover: #a18aff;
      --railgrid-accent-subtle: rgba(139, 107, 255, 0.14);
      --railgrid-success: #2fd6a0;
      --railgrid-success-subtle: rgba(47, 214, 160, 0.12);
      --railgrid-success-border: rgba(47, 214, 160, 0.30);
      --railgrid-warning: #f0a63a;
      --railgrid-warning-subtle: rgba(240, 166, 58, 0.12);
      --railgrid-warning-border: rgba(240, 166, 58, 0.28);
      --railgrid-danger: #ff5d5d;
      --railgrid-danger-subtle: rgba(255, 93, 93, 0.12);
      --railgrid-danger-border: rgba(255, 93, 93, 0.28);
      --railgrid-text-primary: #e9e9f2;
      --railgrid-text-secondary: #8a8ca6;
      --railgrid-text-muted: #8587a1;
      --railgrid-on-accent: #0a0b12;
      --railgrid-shadow-card: 0 1px 2px rgba(10, 11, 18, 0.40);
      --railgrid-font-sans: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
      --railgrid-font-mono: ui-monospace, "SFMono-Regular", Menlo, Monaco, Consolas, monospace;
    }

    @media (prefers-color-scheme: light) {
      :root {
        --railgrid-surface: #f1f1f6;
        --railgrid-surface-raised: #ffffff;
        --railgrid-surface-overlay: #eaeaf2;
        --railgrid-surface-hover: #e3e3ee;
        --railgrid-border-subtle: #e7e6f1;
        --railgrid-border-default: #dfdeeb;
        --railgrid-accent: #6b48e8;
        --railgrid-accent-hover: #5a38d6;
        --railgrid-accent-subtle: rgba(107, 72, 232, 0.1);
        --railgrid-success: #067246;
        --railgrid-success-subtle: #e5f6ef;
        --railgrid-success-border: rgba(12, 156, 102, 0.30);
        --railgrid-warning: #8f5500;
        --railgrid-warning-subtle: #fdf2e0;
        --railgrid-warning-border: rgba(143, 85, 0, 0.22);
        --railgrid-danger: #b22a32;
        --railgrid-danger-subtle: #fcebec;
        --railgrid-danger-border: rgba(178, 42, 50, 0.24);
        --railgrid-text-primary: #14152a;
        --railgrid-text-secondary: #565975;
        --railgrid-text-muted: #60637b;
        --railgrid-on-accent: #ffffff;
        --railgrid-shadow-card: 0 1px 2px rgba(20, 21, 42, 0.05);
      }
    }

    *, *::before, *::after { box-sizing: border-box; }
    html, body { min-height: 100%; }
    body {
      min-width: 320px;
      margin: 0;
      background: var(--railgrid-surface);
      color: var(--railgrid-text-primary);
      font-family: var(--railgrid-font-sans);
      font-size: 16px;
      line-height: 1.5;
      accent-color: var(--railgrid-accent);
      -webkit-font-smoothing: antialiased;
    }
    ::selection {
      background: var(--railgrid-accent-subtle);
      color: var(--railgrid-text-primary);
    }
    .railgrid-brand-header {
      text-align: center;
    }
    .railgrid-brand {
      display: inline-flex;
      align-items: center;
      gap: 10px;
      color: var(--railgrid-text-primary);
      font-size: 22px;
      font-weight: 700;
      letter-spacing: 0.08em;
      line-height: 1;
      text-transform: uppercase;
    }
    .railgrid-brand__mark {
      width: 28px;
      height: 28px;
      flex: 0 0 28px;
      color: var(--railgrid-accent);
    }
    .railgrid-brand__rails {
      width: 64px;
      height: 8px;
      margin: 16px auto 0;
      border-top: 1px solid var(--railgrid-border-default);
      border-bottom: 1px solid var(--railgrid-border-default);
    }
    @media (prefers-reduced-motion: reduce) {
      *, *::before, *::after { animation-duration: 0.01ms !important; transition-duration: 0.01ms !important; }
    }
`

// BrandHeaderHTML renders the shared Railgrid Hexagon mark, wordmark, and
// double-rail divider styled by BaseStyles.
const BrandHeaderHTML = `<div class="railgrid-brand-header">
      <div class="railgrid-brand" aria-label="Railgrid">
        <svg class="railgrid-brand__mark" viewBox="0 0 24 24" width="28" height="28" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
          <path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"/>
        </svg>
        <span>Railgrid</span>
      </div>
      <div class="railgrid-brand__rails" aria-hidden="true"></div>
    </div>`

// Page is the caller-owned content for a status document. Script is an
// optional, trusted script element owned by the caller; it is inserted after
// the status markup so the caller can preserve its own browser-flow behavior.
// Callers should build it with html/template. Display strings are escaped by
// the html/template renderer.
type Page struct {
	Title   string
	Heading string
	Message string
	State   State
	Script  template.HTML
}

// Render writes a bounded, branded status document. It only renders the
// presentation; callers retain ownership of response headers, CSP, auth, and
// callback behavior.
func Render(w io.Writer, page Page) error {
	page.State = normalizeState(page.State)
	return pageTemplate.Execute(w, page)
}

func normalizeState(state State) State {
	if state == Error {
		return Error
	}
	return Success
}

var pageTemplate = template.Must(template.New("railgrid-status-page").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{ .Title }}</title>
  <style>` + BaseStyles + `
    .railgrid-status {
      display: grid;
      min-height: 100vh;
      min-height: 100dvh;
      align-content: center;
      justify-items: center;
      gap: 28px;
      padding: 48px 24px;
    }
    .railgrid-status__surface {
      width: min(100%, 28rem);
      padding: 32px;
      border: 1px solid var(--railgrid-border-default);
      border-radius: 6px;
      background: var(--railgrid-surface-raised);
      box-shadow: var(--railgrid-shadow-card);
      text-align: center;
    }
    .railgrid-status__icon {
      display: inline-flex;
      width: 40px;
      height: 40px;
      align-items: center;
      justify-content: center;
      margin: 0 auto 16px;
      border: 1px solid transparent;
      border-radius: 4px;
    }
    .railgrid-status__icon svg {
      width: 20px;
      height: 20px;
    }
    .railgrid-status--success .railgrid-status__icon {
      background: var(--railgrid-success-subtle);
      border-color: var(--railgrid-success-border);
      color: var(--railgrid-success);
    }
    .railgrid-status--error .railgrid-status__icon {
      background: var(--railgrid-danger-subtle);
      border-color: var(--railgrid-danger-border);
      color: var(--railgrid-danger);
    }
    h1 {
      margin: 0;
      color: var(--railgrid-text-primary);
      font-size: 22px;
      font-weight: 600;
      letter-spacing: -0.02em;
      line-height: 1.25;
      overflow-wrap: anywhere;
    }
    p {
      max-width: 42ch;
      margin: 10px auto 0;
      font-size: 14px;
      line-height: 1.5;
      color: var(--railgrid-text-secondary);
      text-wrap: balance;
      overflow-wrap: anywhere;
    }
    @media (max-width: 480px) {
      .railgrid-status { gap: 24px; padding: 32px 16px; }
      .railgrid-status__surface { padding: 24px 20px; }
    }
    @media (forced-colors: active) {
      .railgrid-status__surface,
      .railgrid-status__icon {
        border-color: CanvasText;
      }
    }
  </style>
</head>
<body>
  <main class="railgrid-status railgrid-status--{{ .State }}">
    ` + BrandHeaderHTML + `
    <section class="railgrid-status__surface" {{ if eq .State "error" }}role="alert" aria-live="assertive"{{ else }}role="status" aria-live="polite"{{ end }} aria-labelledby="status-heading" aria-describedby="status-message">
      <div class="railgrid-status__icon" aria-hidden="true">
        {{ if eq .State "error" }}
        <svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" focusable="false">
          <circle cx="12" cy="12" r="10"/>
          <line x1="12" y1="8" x2="12" y2="12"/>
          <line x1="12" y1="16" x2="12.01" y2="16"/>
        </svg>
        {{ else }}
        <svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" focusable="false">
          <circle cx="12" cy="12" r="10"/>
          <path d="m9 12 2 2 4-4"/>
        </svg>
        {{ end }}
      </div>
      <h1 id="status-heading">{{ .Heading }}</h1>
      <p id="status-message">{{ .Message }}</p>
    </section>
  </main>
  {{ if .Script }}{{ .Script }}{{ end }}
</body>
</html>`))
