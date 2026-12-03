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

package resulttypes

import (
	"strings"
)

// Resource citations let an assistant point at an object it actually read.
//
// Each object the conversation has evidence for (a tool result's source, or a
// resource the user attached to their message) gets a short reference derived
// from its UID. The model writes a name it wants linked as a Markdown link to
// that reference — [checkout](#resource=o_1a2b3c4d5e6f) — and the portal
// resolves the reference against the evidence recorded in the transcript. A
// reference with no recorded object, or one the viewer cannot open, renders
// as the plain name. Nothing here grants access: the reference is only a way
// to say "this object", and the portal rechecks the viewer's access and the
// object's UID when the link is opened.
//
// The portal computes the same reference (agentkit/resourceCitations.ts).
// Both test suites check test/fixtures/resource-citation-refs.json, so a
// change to either derivation must update that fixture.

// CitationLinkPrefix is the Markdown link target prefix the model writes.
const CitationLinkPrefix = "#resource="

const citationRefHexLen = 12

// ObjectCitationRef returns the citation reference for an object UID, or ""
// when the UID has too little hex to derive one. Distinct objects in one
// conversation share a reference only on a 48-bit prefix collision, which the
// portal treats as ambiguous and renders as plain text.
func ObjectCitationRef(uid string) string {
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
// returns "" when none of objects has a usable reference.
func CitationGuidance(heading string, objects []SourceObject) string {
	var lines []string
	seen := map[string]bool{}
	for _, o := range objects {
		ref := ObjectCitationRef(o.UID)
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		resource := o.Resource
		if o.Group != "" {
			resource += "." + o.Group
		}
		name := o.Name
		if o.Namespace != "" {
			name = o.Namespace + "/" + name
		}
		lines = append(lines, "- "+resource+" "+name+": "+CitationLinkPrefix+ref)
	}
	if len(lines) == 0 {
		return ""
	}
	return heading + " When your reply mentions one of them by name, write that name as a Markdown link to its reference, for example [checkout](" +
		CitationLinkPrefix + "o_1a2b3c4d5e6f), so the reader can open that exact object. Use only references listed in this conversation; write any other name as plain text. " +
		"You cannot open pages or navigate for the reader: when they ask to be taken to one of these objects, give them its link and never say you opened it.\n" +
		strings.Join(lines, "\n")
}
