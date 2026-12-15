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

package mcpsources

import (
	"strings"
)

// Resource citations let an assistant point at an object it actually read.
//
// Each object a tool result names as a source gets a short reference derived
// from its UID. The model writes a name it wants linked as a Markdown link to
// that reference — [checkout](#resource=o_1a2b3c4d5e6f) — and the console
// resolves the reference against the sources recorded on the tool items of
// the transcript. A reference with no recorded object, or one no add-on page
// shows, renders as the plain name. Nothing here grants access: the reference
// only says "this object".
//
// The console computes the same reference (portal/src/agentkit/
// resourceCitations.ts). Both test suites read testdata/
// resource-citation-refs.json, so a change to either derivation must update
// that fixture.

// CitationLinkPrefix is the Markdown link target prefix the model writes.
const CitationLinkPrefix = "#resource="

const citationRefHexLen = 12

// CitationRef returns the citation reference for an object UID, or "" when
// the UID has too little hex to derive one. Distinct objects in one
// conversation share a reference only on a 48-bit prefix collision, which the
// console treats as ambiguous and renders as plain text.
func CitationRef(uid string) string {
	var b strings.Builder
	b.WriteString("o_")
	n := 0
	for _, c := range strings.ToLower(uid) {
		if n == citationRefHexLen {
			break
		}
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') {
			b.WriteRune(c)
			n++
		}
	}
	if n < citationRefHexLen {
		return ""
	}
	return b.String()
}

// CitationGuidance tells the model which objects it may cite and how. It
// returns "" when none of refs has a usable reference.
func CitationGuidance(heading string, refs []Reference) string {
	var lines []string
	seen := map[string]bool{}
	for _, ref := range refs {
		o := ref.Object
		citation := CitationRef(o.UID)
		if citation == "" || seen[citation] {
			continue
		}
		seen[citation] = true
		resource := o.Resource
		if o.Group != "" {
			resource += "." + o.Group
		}
		name := o.Name
		if o.Namespace != "" {
			name = o.Namespace + "/" + name
		}
		display := name
		if label := strings.Join(strings.Fields(ref.Label), " "); label != "" && label != name && label != o.Name {
			display = label + " (" + name + ")"
		}
		lines = append(lines, "- "+resource+" "+display+": "+CitationLinkPrefix+citation)
	}
	if len(lines) == 0 {
		return ""
	}
	return heading + " When your reply mentions one of them, write its title or name as a Markdown link to its reference, for example [checkout](" +
		CitationLinkPrefix + "o_1a2b3c4d5e6f), so the reader can open that exact object. Use only references listed in this conversation; write any other name as plain text. " +
		"You cannot open pages or navigate for the reader: when they ask to be taken to one of these objects, give them its link and never say you opened it.\n" +
		strings.Join(lines, "\n")
}
