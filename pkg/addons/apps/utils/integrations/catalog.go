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

package integrations

// The action catalog: for each add-on bound in a workspace, the resources it
// serves verbs on and the verbs, each an action a project may be granted.
// It is discovery, never a registry: it is read from the workspace as it is
// (discovery.go) and built here, in App Studio's provider catalog shape, so
// its console ports as it is.
//
// An action is a verb on a resource of an add-on's API version: its name is
// the verb, its version the API version ("env/v1alpha1"). Its contract is
// what a call carries: the address and the verb's envelope, {"input": …} in,
// {"result": …} out. The schema of the verb's own Request kind lives in the
// add-on's workspace, which no identity a workspace hands out can read, so
// it is not part of the contract; the digest a person approves is of the
// contract as it is described here, and changes when it does.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
)

// Entry is one bound add-on in the catalog (App Studio's provider catalog
// entry).
type Entry struct {
	// Name is the add-on's name, as the workspace bound it.
	Name string `json:"name"`
	// DisplayName is how the console names it: its name, capitalized.
	DisplayName string `json:"displayName"`
	// Ready is a binding kcp reports Bound.
	Ready bool `json:"ready"`
	// UI says the add-on brings pages of its own (its export has a ui
	// resource): the Providers tab opens them.
	UI bool `json:"ui"`
	// MCP says the add-on serves tools (its export has an mcp resource).
	MCP    bool   `json:"mcp"`
	Export Export `json:"export"`
}

// Export is an add-on's APIExport as the catalog sees it.
type Export struct {
	Name      string           `json:"name"`
	Resources []ExportResource `json:"resources"`
}

// ExportResource is one resource of an export that serves actions.
type ExportResource struct {
	Name       string   `json:"name"`
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Actions    []Action `json:"actions"`
}

// Action is one action of the catalog (App Studio's catalog action).
type Action struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Version       string          `json:"version"`
	DisplayName   string          `json:"displayName"`
	Description   string          `json:"description"`
	InputSchema   json.RawMessage `json:"inputSchema"`
	OutputSchema  json.RawMessage `json:"outputSchema"`
	SchemaDigest  string          `json:"schemaDigest"`
	ExecutionMode string          `json:"executionMode"`
	ReadOnly      bool            `json:"readOnly"`
	Risk          string          `json:"risk"`
	Idempotency   string          `json:"idempotency"`
	Consent       Consent         `json:"consent"`
}

// Consent is what approving an action asks of a person. Every action asks:
// granting one widens what the project's identity may do.
type Consent struct {
	Required bool   `json:"required"`
	Prompt   string `json:"prompt"`
	Scope    string `json:"scope"`
}

// envelopeSchema is the schema of a verb's envelope member: an object the
// serving add-on defines.
var envelopeSchema = json.RawMessage(`{"type":"object","x-kubernetes-preserve-unknown-fields":true}`)

// contract is what an action's digest is of.
type contract struct {
	APIVersion   string          `json:"apiVersion"`
	Kind         string          `json:"kind"`
	Resource     string          `json:"resource"`
	Verb         string          `json:"verb"`
	Method       string          `json:"method"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
}

// Digest is the digest of a contract's canonical JSON.
func digest(c contract) string {
	raw, _ := json.Marshal(c)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// NewAction is the catalog's action for verb on resource (of kind, at
// apiVersion) of add-on.
func NewAction(addon, apiVersion, kind, resource, verb string) Action {
	version := apiVersion
	if i := strings.LastIndex(apiVersion, "/"); i >= 0 {
		version = apiVersion[i+1:]
	}
	c := contract{
		APIVersion: apiVersion, Kind: kind, Resource: resource, Verb: verb, Method: "POST",
		InputSchema: envelopeSchema, OutputSchema: envelopeSchema,
	}
	return Action{
		ID: verb + "/" + version, Name: verb, Version: version,
		DisplayName:   humanize(verb),
		Description:   "The " + addon + " add-on's " + verb + " verb on a " + kind + ": POST {\"input\": …} to " + resource + "/<name>/" + verb + ".",
		InputSchema:   c.InputSchema,
		OutputSchema:  c.OutputSchema,
		SchemaDigest:  digest(c),
		ExecutionMode: "sync",
		Risk:          "unspecified",
		Idempotency:   "unspecified",
		Consent: Consent{
			Required: true,
			Prompt:   "Allow the project to call " + verb + " on this " + kind + " as itself.",
			Scope:    "create " + resource + "/" + verb + " on this " + kind + " only",
		},
	}
}

// humanize is a verb as a label: "mint-registry-token" is "Mint registry
// token".
func humanize(verb string) string {
	words := strings.FieldsFunc(verb, func(r rune) bool { return r == '-' || r == '_' })
	if len(words) == 0 {
		return verb
	}
	words[0] = strings.ToUpper(words[0][:1]) + words[0][1:]
	return strings.Join(words, " ")
}

// Bound is one add-on binding of a workspace as discovery read it.
type Bound struct {
	// Name is the binding's name, which is the add-on's.
	Name   string
	Export string
	Ready  bool
	// Groups are the API groups it binds, each at the version kcp serves.
	Groups map[string]string
	// Resources are the resources it binds, by group.
	Resources map[string][]string
	// Kinds are the kinds of its resources, by "group/resource", from API
	// discovery.
	Kinds map[string]string
}

// VerbRule is a "<resource>/<verb>" of group a workspace's tools role
// lists.
type VerbRule struct {
	Group, Resource, Verb string
}

// Build is the catalog of the bound add-ons and the verbs the workspace
// serves, omitting skipGroup (apps.ai.railgrid.ai: a project does not integrate
// with itself, while still exposing sibling groups such as agents.ai.railgrid.ai
// when served by the same add-on). Every add-on with at least one remaining
// group is listed, with the resources of its groups that serve verbs; a
// resource whose kind discovery did not name is left out, it cannot be addressed.
func Build(bound []Bound, verbs []VerbRule, skipGroup string) []Entry {
	byGroup := map[string][]VerbRule{}
	for _, v := range verbs {
		byGroup[v.Group] = append(byGroup[v.Group], v)
	}
	out := make([]Entry, 0, len(bound))
	for _, b := range bound {
		if b.Name == "" {
			continue
		}
		entry := Entry{Name: b.Name, DisplayName: displayName(b.Name), Ready: b.Ready, Export: Export{Name: b.Export, Resources: []ExportResource{}}}
		groups := make([]string, 0, len(b.Groups))
		for group := range b.Groups {
			if skipGroup != "" && group == skipGroup {
				continue
			}
			groups = append(groups, group)
		}
		if len(b.Groups) > 0 && len(groups) == 0 {
			continue
		}
		sort.Strings(groups)
		for _, group := range groups {
			for _, r := range b.Resources[group] {
				switch r {
				case "ui":
					entry.UI = true
				case "mcp":
					entry.MCP = true
				}
			}
			version := b.Groups[group]
			resources := map[string][]string{}
			for _, v := range byGroup[group] {
				resources[v.Resource] = append(resources[v.Resource], v.Verb)
			}
			names := make([]string, 0, len(resources))
			for name := range resources {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, resource := range names {
				kind := b.Kinds[group+"/"+resource]
				if kind == "" || version == "" {
					continue
				}
				apiVersion := group + "/" + version
				verbs := resources[resource]
				sort.Strings(verbs)
				actions := make([]Action, 0, len(verbs))
				for i, verb := range verbs {
					if i > 0 && verbs[i-1] == verb {
						continue
					}
					actions = append(actions, NewAction(b.Name, apiVersion, kind, resource, verb))
				}
				entry.Export.Resources = append(entry.Export.Resources, ExportResource{Name: resource, APIVersion: apiVersion, Kind: kind, Actions: actions})
			}
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func displayName(name string) string {
	if name == "" {
		return name
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// Lookup finds the catalog's action name/version on the resource ref
// addresses, of the add-on provider.
func Lookup(catalog []Entry, provider, apiVersion, resource, name, version string) (Action, bool) {
	for _, entry := range catalog {
		if entry.Name != strings.TrimSpace(provider) {
			continue
		}
		for _, r := range entry.Export.Resources {
			if r.APIVersion != strings.TrimSpace(apiVersion) || r.Name != strings.TrimSpace(resource) {
				continue
			}
			for _, a := range r.Actions {
				if strings.EqualFold(a.Name, name) && strings.EqualFold(a.Version, version) {
					return a, true
				}
			}
		}
	}
	return Action{}, false
}

// ResourceActions is the catalog's actions on the resource of apiVersion of
// the add-on provider.
func ResourceActions(catalog []Entry, provider, apiVersion, resource string) ([]Action, string, bool) {
	for _, entry := range catalog {
		if entry.Name != strings.TrimSpace(provider) {
			continue
		}
		for _, r := range entry.Export.Resources {
			if r.APIVersion == strings.TrimSpace(apiVersion) && r.Name == strings.TrimSpace(resource) {
				return r.Actions, r.Kind, true
			}
		}
	}
	return nil, "", false
}
