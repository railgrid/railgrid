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

package portal

import (
	"net/http"
)

// MCPAppSandboxPath is the proxy document of an attended MCP App result
// view (the agents add-on's chat). The console frames it in an iframe with
// sandbox="allow-scripts"; it frames the app's HTML in a second one, as
// srcdoc, and relays the MCP Apps JSON-RPC messages between the console and
// the app, and nothing else.
//
// The hub serves it, from this binary, with its own header: the document
// and its policy are the hub's, never an add-on's, and the console's policy
// (script-src 'self') does not apply to it.
const MCPAppSandboxPath = PathPrefix + "/mcp-app-sandbox.html"

// mcpAppSandboxCSP is the proxy's Content-Security-Policy. The app frame is
// srcdoc, so it inherits this policy as well as any it declares itself
// (policies only combine restrictively): whatever the app's HTML says, it
// connects nowhere, loads no script or style but its own inline ones, and
// no image or font but data: and blob:.
//
// script-src is 'unsafe-inline' and cannot be a hash: a hash or nonce
// disables 'unsafe-inline', and the inherited policy would then refuse the
// app's own inline scripts, which a single-file MCP App is made of. The
// proxy's script is static and the document reflects nothing a request
// carries, so there is no markup an attacker could inject into it.
//
// sandbox allow-scripts makes the document an opaque origin even when it is
// opened on its own, outside the console's sandboxed iframe; frame-ancestors
// lets only the console's origin frame it.
const mcpAppSandboxCSP = "default-src 'none'; " +
	"script-src 'unsafe-inline'; " +
	"style-src 'unsafe-inline'; " +
	"img-src data: blob:; " +
	"font-src data:; " +
	"connect-src 'none'; " +
	"media-src 'none'; " +
	"frame-src about:; " +
	"child-src about:; " +
	"worker-src 'none'; " +
	"manifest-src 'none'; " +
	"object-src 'none'; " +
	"form-action 'none'; " +
	"base-uri 'none'; " +
	"frame-ancestors 'self'; " +
	"sandbox allow-scripts"

// mcpAppSandboxDocument relays only JSON-RPC 2.0 messages: from the console
// (its parent) to the app, and from the app to the console. The first
// message it acts on itself is ui/notifications/sandbox-resource-ready,
// once: the app's HTML, which it frames as srcdoc with sandbox
// "allow-scripts" and nothing else. It reads no storage, makes no request
// and holds no credential.
const mcpAppSandboxDocument = `<!doctype html><html><head><meta charset="utf-8"><title>App</title>` +
	`<style>html,body{width:100%;height:100%;margin:0;overflow:hidden;background:transparent}iframe{position:fixed;inset:0;width:100%;height:100%;margin:0;border:0;background:transparent}</style>` +
	`</head><body><script>
(() => {
  'use strict';
  let appFrame = null;
  let appWindow = null;
  let resourceLoaded = false;
  const isRPC = value => value !== null && typeof value === 'object' && value.jsonrpc === '2.0' &&
    (typeof value.method === 'string' || typeof value.id === 'string' || typeof value.id === 'number');
  window.addEventListener('message', event => {
    if (event.source === window.parent) {
      const message = event.data;
      if (!isRPC(message)) return;
      if (message.method === 'ui/notifications/sandbox-resource-ready') {
        const params = message.params || {};
        if (resourceLoaded || typeof params.html !== 'string' || params.sandbox !== 'allow-scripts') return;
        resourceLoaded = true;
        appFrame = document.createElement('iframe');
        appFrame.setAttribute('sandbox', 'allow-scripts');
        appFrame.setAttribute('referrerpolicy', 'no-referrer');
        appFrame.setAttribute('title', 'App');
        appFrame.srcdoc = params.html;
        document.body.appendChild(appFrame);
        appWindow = appFrame.contentWindow;
        return;
      }
      if (appWindow) appWindow.postMessage(message, '*');
      return;
    }
    if (appWindow && event.source === appWindow && isRPC(event.data)) window.parent.postMessage(event.data, '*');
  });
  window.parent.postMessage({ jsonrpc: '2.0', method: 'ui/notifications/sandbox-proxy-ready', params: {} }, '*');
})();
</script></body></html>`

// mcpAppSandbox serves the proxy document with its own headers, and
// nothing else: it answers no other path.
func mcpAppSandbox(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", mcpAppSandboxCSP)
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(mcpAppSandboxDocument))
}

// withMCPAppSandbox answers MCPAppSandboxPath itself, before the console's
// handler and its security headers.
func withMCPAppSandbox(console http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == MCPAppSandboxPath {
			mcpAppSandbox(w, r)
			return
		}
		console.ServeHTTP(w, r)
	})
}
