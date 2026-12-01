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

package providers

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	providersv1alpha1 "github.com/railgrid/railgrid/apis/providers/v1alpha1"
)

// ProviderConsentDTO is the hub-generated plain-language summary of what
// enabling a provider allows it to do, paired with the exact source claims
// behind each sentence.
type ProviderConsentDTO struct {
	Groups          []ConsentGroupDTO  `json:"groups,omitempty"`
	Footnote        string             `json:"footnote,omitempty"`
	FootnoteSources []ConsentSourceDTO `json:"footnoteSources,omitempty"`
	TechnicalCount  int                `json:"technicalCount"`
}

// ConsentGroupDTO groups consent items by where the capability applies.
type ConsentGroupDTO struct {
	Where string           `json:"where"`
	Items []ConsentItemDTO `json:"items"`
}

// ConsentItemDTO is one plain-language bullet in a consent group.
type ConsentItemDTO struct {
	Text      string             `json:"text"`
	Sensitive bool               `json:"sensitive"`
	Note      string             `json:"note,omitempty"`
	Sources   []ConsentSourceDTO `json:"sources"`
}

// ConsentSourceDTO ties a consent sentence back to its underlying claim or hub
// capability.
type ConsentSourceDTO struct {
	Group    string   `json:"group"`
	Resource string   `json:"resource"`
	Verbs    []string `json:"verbs,omitempty"`
}

// GenerateConsent builds the plain-language consent summary for p from its
// declared requirements and hub access, resolving serving provider metadata via
// resolve when available.
func GenerateConsent(p Provider, resolve func(name string) (Provider, bool)) *ProviderConsentDTO {
	if len(p.Requires) == 0 && len(p.HubAccess) == 0 {
		return nil
	}

	out := &ProviderConsentDTO{}
	foreignOrder := []string{}
	foreignGroups := map[string]*consentGroupAccumulator{}
	workspaceGroup := &consentGroupAccumulator{where: "this workspace"}
	railgridGroup := &consentGroupAccumulator{where: "Railgrid"}

	for _, req := range p.Requires {
		if req.Provider != "" {
			var serving Provider
			var hasServing bool
			if resolve != nil {
				serving, hasServing = resolve(req.Provider)
			}
			where := req.Provider
			if hasServing && strings.TrimSpace(serving.DisplayName) != "" {
				where = serving.DisplayName
			}
			acc, ok := foreignGroups[req.Provider]
			if !ok {
				acc = &consentGroupAccumulator{where: where}
				foreignGroups[req.Provider] = acc
				foreignOrder = append(foreignOrder, req.Provider)
			}
			appendForeignRequirement(acc, req, serving, hasServing)
			continue
		}

		appendBuiltinRequirement(out, workspaceGroup, p.Name, req)
	}

	for _, h := range p.HubAccess {
		railgridGroup.addItem(hubAccessConsentItem(h))
	}

	for _, providerName := range foreignOrder {
		if g := foreignGroups[providerName].finalize(); len(g.Items) > 0 {
			out.Groups = append(out.Groups, g)
			for _, it := range g.Items {
				out.TechnicalCount += len(it.Sources)
			}
		}
	}
	if g := workspaceGroup.finalize(); len(g.Items) > 0 {
		out.Groups = append(out.Groups, g)
		for _, it := range g.Items {
			out.TechnicalCount += len(it.Sources)
		}
	}
	if g := railgridGroup.finalize(); len(g.Items) > 0 {
		out.Groups = append(out.Groups, g)
		for _, it := range g.Items {
			out.TechnicalCount += len(it.Sources)
		}
	}
	out.TechnicalCount += len(out.FootnoteSources)

	if len(out.Groups) == 0 && out.Footnote == "" {
		return nil
	}
	return out
}

type consentGroupAccumulator struct {
	where       string
	plainByVerb map[string][]plainResourceEntry
	plainOrder  []string
	coordByRes  map[string][]coordEntry
	coordOrder  []string
	items       []ConsentItemDTO
}

type plainResourceEntry struct {
	kindPlural string
	source     ConsentSourceDTO
}

type coordEntry struct {
	label  string
	source ConsentSourceDTO
}

func (a *consentGroupAccumulator) addItem(item ConsentItemDTO) {
	a.items = append(a.items, item)
}

func (a *consentGroupAccumulator) addPlain(verbPhrase, kindPlural string, source ConsentSourceDTO) {
	if a.plainByVerb == nil {
		a.plainByVerb = map[string][]plainResourceEntry{}
	}
	if _, exists := a.plainByVerb[verbPhrase]; !exists {
		a.plainOrder = append(a.plainOrder, verbPhrase)
	}
	a.plainByVerb[verbPhrase] = append(a.plainByVerb[verbPhrase], plainResourceEntry{
		kindPlural: kindPlural,
		source:     source,
	})
}

func (a *consentGroupAccumulator) addCoord(kindPlural, label string, source ConsentSourceDTO) {
	if a.coordByRes == nil {
		a.coordByRes = map[string][]coordEntry{}
	}
	if _, exists := a.coordByRes[kindPlural]; !exists {
		a.coordOrder = append(a.coordOrder, kindPlural)
	}
	a.coordByRes[kindPlural] = append(a.coordByRes[kindPlural], coordEntry{
		label:  label,
		source: source,
	})
}

func (a *consentGroupAccumulator) finalize() ConsentGroupDTO {
	var all []ConsentItemDTO

	if len(a.plainOrder) > 0 {
		var parts []string
		var sources []ConsentSourceDTO
		for _, verbPhrase := range a.plainOrder {
			entries := a.plainByVerb[verbPhrase]
			kinds := make([]string, 0, len(entries))
			for _, e := range entries {
				kinds = append(kinds, e.kindPlural)
				sources = append(sources, e.source)
			}
			parts = append(parts, fmt.Sprintf("%s %s", verbPhrase, joinEnglishList(kinds)))
		}
		sentence := capitalizeFirst(strings.Join(parts, "; "))
		all = append(all, ConsentItemDTO{
			Text:      sentence,
			Sensitive: false,
			Sources:   sources,
		})
	}

	for _, kindPlural := range a.coordOrder {
		entries := a.coordByRes[kindPlural]
		labels := make([]string, 0, len(entries))
		sources := make([]ConsentSourceDTO, 0, len(entries))
		for _, e := range entries {
			labels = append(labels, e.label)
			sources = append(sources, e.source)
		}
		all = append(all, ConsentItemDTO{
			Text:      fmt.Sprintf("Work with %s: %s", kindPlural, strings.Join(labels, ", ")),
			Sensitive: false,
			Sources:   sources,
		})
	}

	all = append(all, a.items...)

	var nonSensitive, sensitive []ConsentItemDTO
	for _, item := range all {
		if item.Sensitive {
			sensitive = append(sensitive, item)
		} else {
			nonSensitive = append(nonSensitive, item)
		}
	}
	ordered := make([]ConsentItemDTO, 0, len(all))
	ordered = append(ordered, nonSensitive...)
	ordered = append(ordered, sensitive...)

	return ConsentGroupDTO{
		Where: a.where,
		Items: ordered,
	}
}

func requiredVerbsToStrings(verbs []providersv1alpha1.ProviderRequiredVerb) []string {
	if len(verbs) == 0 {
		return nil
	}
	out := make([]string, len(verbs))
	for i, v := range verbs {
		out[i] = string(v)
	}
	return out
}

func appendForeignRequirement(
	acc *consentGroupAccumulator,
	req providersv1alpha1.ProviderRequirement,
	serving Provider,
	hasServing bool,
) {
	for _, res := range req.Resources {
		verbs := requiredVerbsToStrings(res.Verbs)
		source := ConsentSourceDTO{
			Group:    req.Group,
			Resource: res.Name,
			Verbs:    verbs,
		}

		if resName, verbName, ok := strings.Cut(res.Name, "/"); ok {
			kindPlural := resolveKindPlural(resName, serving, hasServing)
			summary, label, sensitive, hasSummary := resolveVerbConsent(resName, verbName, serving, hasServing)
			if isSensitiveFloorVerb(verbName) {
				sensitive = true
			}
			if sensitive {
				text := summary
				if !hasSummary {
					text = rawFallbackText(req.Group, res.Name, verbs)
				}
				acc.addItem(ConsentItemDTO{
					Text:      text,
					Sensitive: true,
					Sources:   []ConsentSourceDTO{source},
				})
				continue
			}
			if !hasSummary {
				acc.addItem(ConsentItemDTO{
					Text:      rawFallbackText(req.Group, res.Name, verbs),
					Sensitive: true,
					Sources:   []ConsentSourceDTO{source},
				})
				continue
			}
			if label == "" {
				label = humanizeIdentifier(verbName)
			}
			acc.addCoord(kindPlural, label, source)
			continue
		}

		kindPlural := resolveKindPlural(res.Name, serving, hasServing)
		verbPhrase, known := classifyPlainVerbs(verbs)
		if !known {
			acc.addItem(ConsentItemDTO{
				Text:      rawFallbackText(req.Group, res.Name, verbs),
				Sensitive: true,
				Sources:   []ConsentSourceDTO{source},
			})
			continue
		}
		acc.addPlain(verbPhrase, kindPlural, source)
	}
}

func appendBuiltinRequirement(
	out *ProviderConsentDTO,
	workspaceGroup *consentGroupAccumulator,
	providerName string,
	req providersv1alpha1.ProviderRequirement,
) {
	for _, res := range req.Resources {
		verbs := requiredVerbsToStrings(res.Verbs)
		source := ConsentSourceDTO{
			Group:    req.Group,
			Resource: res.Name,
			Verbs:    verbs,
		}

		switch {
		case req.Group == "authorization.k8s.io" && res.Name == "subjectaccessreviews":
			out.Footnote = "Checks your permissions before acting for you."
			out.FootnoteSources = append(out.FootnoteSources, source)

		case req.Group == "authentication.k8s.io" && res.Name == "tokenreviews":
			workspaceGroup.addItem(ConsentItemDTO{
				Text:      "Verify credentials presented to it",
				Sensitive: false,
				Sources:   []ConsentSourceDTO{source},
			})

		case req.Group == "" && res.Name == "secrets":
			labels := map[string]string(nil)
			if res.Selector != nil {
				labels = res.Selector.MatchLabels
			}
			if len(labels) == 1 && labels["railgrid.ai/owner"] == providerName {
				workspaceGroup.addItem(ConsentItemDTO{
					Text:      "Keep its own credentials (only ones it created)",
					Sensitive: false,
					Sources:   []ConsentSourceDTO{source},
				})
			} else if len(labels) > 0 {
				keys := make([]string, 0, len(labels))
				for k := range labels {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				pairs := make([]string, 0, len(keys))
				for _, k := range keys {
					pairs = append(pairs, fmt.Sprintf("%s=%s", k, labels[k]))
				}
				workspaceGroup.addItem(ConsentItemDTO{
					Text:      fmt.Sprintf("Read and write secrets labelled %s", strings.Join(pairs, ", ")),
					Sensitive: true,
					Sources:   []ConsentSourceDTO{source},
				})
			} else {
				workspaceGroup.addItem(ConsentItemDTO{
					Text:      rawFallbackText(req.Group, res.Name, verbs),
					Sensitive: true,
					Sources:   []ConsentSourceDTO{source},
				})
			}

		case req.Group == "" && res.Name == "namespaces":
			verbPhrase, known := classifyPlainVerbs(verbs)
			if !known {
				workspaceGroup.addItem(ConsentItemDTO{
					Text:      rawFallbackText(req.Group, res.Name, verbs),
					Sensitive: true,
					Sources:   []ConsentSourceDTO{source},
				})
			} else {
				workspaceGroup.addItem(ConsentItemDTO{
					Text:      fmt.Sprintf("%s namespaces in this workspace", capitalizeFirst(verbPhrase)),
					Sensitive: false,
					Sources:   []ConsentSourceDTO{source},
				})
			}

		default:
			workspaceGroup.addItem(ConsentItemDTO{
				Text:      rawFallbackText(req.Group, res.Name, verbs),
				Sensitive: true,
				Sources:   []ConsentSourceDTO{source},
			})
		}
	}
}

func hubAccessConsentItem(h providersv1alpha1.ProviderHubAccess) ConsentItemDTO {
	scopeWord := "workspace"
	if h.Scope == providersv1alpha1.HubAccessScopeOrg {
		scopeWord = "organization"
	}
	source := ConsentSourceDTO{
		Group:    "hub.railgrid.ai",
		Resource: string(h.Capability),
		Verbs:    []string{string(h.Scope)},
	}

	var text string
	sensitive := false
	switch h.Capability {
	case providersv1alpha1.HubCapabilityMembershipsRead:
		text = fmt.Sprintf("See who is in this %s", scopeWord)
	case providersv1alpha1.HubCapabilityMembershipsInvite:
		text = fmt.Sprintf("Invite people to this %s as members", scopeWord)
		if h.AllowInvite {
			text += ", including people without an account yet"
		}
		sensitive = true
	case providersv1alpha1.HubCapabilityAppAuthUsersResolve:
		text = "Look up existing accounts by email"
	case providersv1alpha1.HubCapabilityAppAccessGrantsManage:
		text = "Manage who can use your apps"
		sensitive = true
	default:
		text = fmt.Sprintf("%s (%s)", h.Capability, scopeWord)
		sensitive = true
	}

	return ConsentItemDTO{
		Text:      text,
		Sensitive: sensitive,
		Note:      h.Reason,
		Sources:   []ConsentSourceDTO{source},
	}
}

func resolveKindPlural(resName string, serving Provider, hasServing bool) string {
	if hasServing && serving.Export != nil {
		for _, r := range serving.Export.Resources {
			if r.Name == resName && strings.TrimSpace(r.Kind) != "" {
				return pluralizePhrase(splitKindWords(r.Kind))
			}
		}
	}
	return humanizeIdentifier(resName)
}

func resolveVerbConsent(
	resName string,
	verbName string,
	serving Provider,
	hasServing bool,
) (summary string, label string, sensitive bool, ok bool) {
	if !hasServing || serving.Export == nil {
		return "", "", false, false
	}
	for _, r := range serving.Export.Resources {
		if r.Name != resName {
			continue
		}
		for _, v := range r.Verbs {
			if v.Name == verbName {
				if v.Consent == nil || strings.TrimSpace(v.Consent.Summary) == "" {
					return "", "", v.Consent != nil && v.Consent.Sensitive, false
				}
				return v.Consent.Summary, v.Consent.Label, v.Consent.Sensitive, true
			}
		}
		for _, a := range r.Actions {
			if a.Name == verbName {
				if strings.TrimSpace(a.Consent.Summary) == "" {
					return "", "", a.Consent.Sensitive, false
				}
				return a.Consent.Summary, a.Consent.Label, a.Consent.Sensitive, true
			}
		}
	}
	return "", "", false, false
}

func isSensitiveFloorVerb(verbName string) bool {
	v := strings.ToLower(verbName)
	if v == "exec" || v == "ssh" || v == "k8s" {
		return true
	}
	return strings.Contains(v, "token") || strings.Contains(v, "credential") || strings.Contains(v, "secret")
}

func classifyPlainVerbs(verbs []string) (string, bool) {
	if len(verbs) == 0 {
		return "", false
	}
	var hasRead, hasCreate, hasChange, hasDelete, hasUnknown bool
	for _, v := range verbs {
		switch v {
		case "get", "list", "watch":
			hasRead = true
		case "create":
			hasCreate = true
		case "update", "patch":
			hasChange = true
		case "delete", "deletecollection":
			hasDelete = true
		default:
			hasUnknown = true
		}
	}
	if hasUnknown {
		return "", false
	}
	var actions []string
	if hasCreate {
		actions = append(actions, "create")
	}
	if hasChange {
		actions = append(actions, "change")
	}
	if hasDelete {
		actions = append(actions, "delete")
	}
	if len(actions) > 0 {
		return joinEnglishList(actions), true
	}
	if hasRead {
		return "see", true
	}
	return "", false
}

func rawFallbackText(group, resource string, verbs []string) string {
	verbText := "the call itself"
	if len(verbs) > 0 {
		verbText = strings.Join(verbs, ", ")
	}
	if group == "" {
		return fmt.Sprintf("%s (%s)", resource, verbText)
	}
	return fmt.Sprintf("%s/%s (%s)", group, resource, verbText)
}

var knownAcronyms = map[string]string{
	"macos":      "macOS",
	"kubernetes": "Kubernetes",
	"linux":      "Linux",
	"github":     "GitHub",
	"git":        "git",
	"http":       "HTTP",
	"api":        "API",
	"ssh":        "SSH",
	"mcp":        "MCP",
	"ai":         "AI",
	"sql":        "SQL",
	"id":         "ID",
	"url":        "URL",
}

func splitKindWords(kind string) string {
	var words []string
	runes := []rune(kind)
	start := 0
	for i := 1; i < len(runes); i++ {
		prev := runes[i-1]
		curr := runes[i]
		nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
		if unicode.IsUpper(curr) && (unicode.IsLower(prev) || (unicode.IsUpper(prev) && nextLower)) {
			words = append(words, string(runes[start:i]))
			start = i
		}
	}
	words = append(words, string(runes[start:]))

	// Merge "Mac" + "OS" into "macOS".
	merged := make([]string, 0, len(words))
	for i := 0; i < len(words); i++ {
		if i+1 < len(words) && strings.EqualFold(words[i], "Mac") && strings.EqualFold(words[i+1], "OS") {
			merged = append(merged, "macOS")
			i++
			continue
		}
		lower := strings.ToLower(words[i])
		if mapped, ok := knownAcronyms[lower]; ok {
			merged = append(merged, mapped)
		} else {
			merged = append(merged, lower)
		}
	}
	return strings.Join(merged, " ")
}

func pluralizePhrase(phrase string) string {
	parts := strings.Fields(phrase)
	if len(parts) == 0 {
		return phrase
	}
	last := parts[len(parts)-1]
	switch {
	case strings.HasSuffix(last, "s") || strings.HasSuffix(last, "x") || strings.HasSuffix(last, "ch") || strings.HasSuffix(last, "sh"):
		last += "es"
	case strings.HasSuffix(last, "y") && len(last) > 1 && !strings.ContainsRune("aeiou", rune(last[len(last)-2])):
		last = last[:len(last)-1] + "ies"
	default:
		last += "s"
	}
	parts[len(parts)-1] = last
	return strings.Join(parts, " ")
}

func humanizeIdentifier(id string) string {
	return strings.ReplaceAll(strings.ReplaceAll(id, "-", " "), "_", " ")
}

func joinEnglishList(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " and " + items[1]
	default:
		return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
	}
}

func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	runes := []rune(s)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}
