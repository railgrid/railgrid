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

// Package longrunning decides which requests kcp exempts from its request
// timeout.
//
// kcp's apiserver gives every request that its long-running check does not
// recognise a deadline (--request-timeout, a minute by default): the
// request's context is cancelled when it passes, which closes whatever kcp
// was forwarding it to. The stock check knows streams by name only: watch,
// and the attach, exec, proxy, log and portforward subresources. An add-on's
// verb is a custom subresource kcp forwards to the add-on's server, under any
// name ("linuxservers/ssh", say), so a terminal session or a streamed
// response through one is cut off at the deadline however active it is.
package longrunning

import (
	"net/http"
	"strings"

	apirequest "k8s.io/apiserver/pkg/endpoints/request"
)

// WithForwardedVerbs extends a long-running check so that a request for a
// custom subresource of a resource in a non-built-in API group, which is a
// verb kcp forwards to an add-on's server, counts as long-running.
//
// Every such request is exempted, not only upgrades: a verb may answer with a
// stream (server-sent events, a watch through an edge) that the client did
// not announce in any header. The add-on's server bounds its own requests
// (see pkg/addons/sdk/virtualworkspace), so kcp's deadline only ever cuts
// off a stream it cannot know the length of.
//
// A resource in such a group is served from a CustomResourceDefinition or an
// APIBinding, whose only subresources of their own are status and scale; any
// other subresource is either served by an add-on or not at all, and then is
// refused at once. Built-in groups keep the stock check, so kcp's own
// subresources (namespaces/finalize, serviceaccounts/token, ...) keep their
// deadline.
func WithForwardedVerbs(base apirequest.LongRunningRequestCheck) apirequest.LongRunningRequestCheck {
	return func(r *http.Request, info *apirequest.RequestInfo) bool {
		if base != nil && base(r, info) {
			return true
		}
		return IsForwardedVerb(info)
	}
}

// streamingEndpoints are the top-level virtual resources an add-on serves
// without an object name, which kcp forwards like a verb and whose answer
// may stream: "mcp" (POST /apis/<group>/<version>/mcp) is an MCP server,
// which answers a tool call with server-sent events for as long as the call
// runs. kcp's RequestInfo reads such a path as a collection with no name,
// so it cannot be told from a CustomResourceDefinition's list but by name;
// "ui" is not here because its files are named objects that do not stream.
var streamingEndpoints = map[string]bool{"mcp": true}

// IsForwardedVerb reports whether a request names a custom subresource of a
// resource in a non-built-in API group, or one of the add-ons' nameless
// streaming endpoints (mcp) in such a group.
func IsForwardedVerb(info *apirequest.RequestInfo) bool {
	if info == nil || !info.IsResourceRequest {
		return false
	}
	if info.Name == "" {
		return info.Namespace == "" && info.Subresource == "" && streamingEndpoints[info.Resource] && !builtinGroup(info.APIGroup)
	}
	switch info.Subresource {
	case "", "status", "scale":
		return false
	}
	return !builtinGroup(info.APIGroup)
}

// builtinGroup reports whether a group is one kcp serves itself rather than
// from a CustomResourceDefinition. A CustomResourceDefinition's group must
// contain a dot, so the legacy groups ("", apps, batch, ...) never are.
func builtinGroup(group string) bool {
	return !strings.Contains(group, ".") ||
		strings.HasSuffix(group, ".k8s.io") ||
		strings.HasSuffix(group, ".kcp.io")
}
