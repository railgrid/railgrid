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

package harness

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// IsModelOrEffortConfigOption reports whether an ACP configOption is a model or
// reasoning/effort selector handled separately from generic composer options.
func IsModelOrEffortConfigOption(id, category string) bool {
	normID := strings.ToLower(strings.TrimSpace(id))
	normCat := strings.ToLower(strings.TrimSpace(category))
	if normCat == "model" || normCat == "thought_level" {
		return true
	}
	switch normID {
	case "model", "effort", "reasoning_effort", "thinking_level", "thought_level":
		return true
	default:
		return false
	}
}

// NonModelConfigOptions returns a deep copy of opts excluding model and
// reasoning/effort selectors.
func NonModelConfigOptions(opts []ConfigOption) []ConfigOption {
	if len(opts) == 0 {
		return nil
	}
	out := make([]ConfigOption, 0, len(opts))
	for _, opt := range opts {
		if IsModelOrEffortConfigOption(opt.ID, opt.Category) {
			continue
		}
		cp := opt
		if len(opt.Options) > 0 {
			cp.Options = append([]ConfigOptionEntry(nil), opt.Options...)
		}
		out = append(out, cp)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// HasConfigOptionKey reports whether desired contains a non-empty entry whose
// trimmed key matches target case-insensitively.
func HasConfigOptionKey(desired map[string]string, target string) bool {
	for k, v := range desired {
		if strings.EqualFold(strings.TrimSpace(k), target) && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// NormalizeOptionFilterText normalizes config/permission option labels for
// consistent ceiling matching across punctuation and curly apostrophes.
func NormalizeOptionFilterText(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	replacer := strings.NewReplacer(
		"\u2019", "'",
		"\u2018", "'",
	)
	s = replacer.Replace(s)
	tokens := strings.FieldsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '\''
	})
	return strings.Join(tokens, " ")
}

func hasAnySubstring(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func hasWordPhrase(field, phrase string) bool {
	if field == "" {
		return false
	}
	return strings.Contains(" "+field+" ", " "+phrase+" ")
}

func anyFieldHasWordPhrase(fields []string, phrases ...string) bool {
	for _, f := range fields {
		for _, p := range phrases {
			if hasWordPhrase(f, p) {
				return true
			}
		}
	}
	return false
}

func anyFieldHasSubstring(fields []string, needles ...string) bool {
	for _, f := range fields {
		if hasAnySubstring(f, needles...) {
			return true
		}
	}
	return false
}

// ValueExceedsPermissionCeilingFields reports whether normalized option text
// fields represent a privilege exceeding ceiling.
func ValueExceedsPermissionCeilingFields(fields []string, ceiling string) bool {
	if ceiling == PermissionModeBypass {
		return false
	}
	if anyFieldHasSubstring(fields,
		"bypass",
		"dontask",
		"fullaccess",
		"yolo",
		"unrestricted",
		"autoapprove",
		"dangerously",
		"skip permissions",
		"agent full access",
		"full auto",
	) || anyFieldHasWordPhrase(fields,
		"dont ask",
		"don't ask",
		"full access",
		"auto approve",
		"allow all",
		"skip permission",
		"trust all",
	) {
		return true
	}
	if ceiling == PermissionModeDefault || ceiling == PermissionModePlan {
		return anyFieldHasSubstring(fields,
			"acceptedits",
			"accept edits",
			"autoedit",
		) || anyFieldHasWordPhrase(fields,
			"accept edits",
			"auto edit",
		)
	}
	return false
}

// ValueExceedsPermissionCeiling reports whether a config option value, label,
// or description represents a privilege exceeding ceiling.
func ValueExceedsPermissionCeiling(value, name, description, ceiling string) bool {
	if ceiling == PermissionModeBypass {
		return false
	}
	fields := []string{
		NormalizeOptionFilterText(value),
		NormalizeOptionFilterText(name),
		NormalizeOptionFilterText(description),
	}
	return ValueExceedsPermissionCeilingFields(fields, ceiling)
}

// FindConfigOption looks up a config option by exact ID, falling back to category.
func FindConfigOption(options []ConfigOption, id, category string) (ConfigOption, bool) {
	for _, opt := range options {
		if id != "" && opt.ID == id {
			return opt, true
		}
	}
	if category != "" {
		for _, opt := range options {
			if opt.Category == category {
				return opt, true
			}
		}
	}
	return ConfigOption{}, false
}

// ValidateConfigOptionValue validates that setting configID to value does not
// exceed ceiling and, when configID is present in opts with enumerated choices,
// matches one of the allowed choices after ceiling filtering.
func ValidateConfigOptionValue(opts []ConfigOption, configID, value, ceiling string) error {
	id := strings.TrimSpace(configID)
	val := strings.TrimSpace(value)
	if id == "" || val == "" {
		return errors.New("configId and value are required")
	}
	category := ""
	if strings.EqualFold(id, "mode") {
		category = "mode"
	}
	if opt, ok := FindConfigOption(opts, id, category); ok {
		if IsModelOrEffortConfigOption(opt.ID, opt.Category) {
			return nil
		}
		for _, entry := range opt.Options {
			if entry.Value == val {
				if ValueExceedsPermissionCeiling(entry.Value, entry.Name, entry.Description, ceiling) {
					return fmt.Errorf("%w: %q exceeds edge ceiling %q", ErrPermissionCeilingExceeded, val, ceiling)
				}
				return nil
			}
		}
		if ValueExceedsPermissionCeiling(val, "", "", ceiling) {
			return fmt.Errorf("%w: %q exceeds edge ceiling %q", ErrPermissionCeilingExceeded, val, ceiling)
		}
		if len(opt.Options) > 0 {
			return fmt.Errorf("value %q is not advertised for config option %q", val, id)
		}
		return nil
	}
	if IsModelOrEffortConfigOption(id, "") {
		return nil
	}
	if ValueExceedsPermissionCeiling(val, "", "", ceiling) {
		return fmt.Errorf("%w: %q exceeds edge ceiling %q", ErrPermissionCeilingExceeded, val, ceiling)
	}
	return nil
}

// FilterConfigOptions returns a deep copy of opts with any selectable values
// exceeding ceiling removed (when ceiling != bypassPermissions).
func FilterConfigOptions(opts []ConfigOption, ceiling string) []ConfigOption {
	if len(opts) == 0 {
		return nil
	}
	out := make([]ConfigOption, 0, len(opts))
	for _, opt := range opts {
		cp := opt
		if len(opt.Options) > 0 {
			filtered := make([]ConfigOptionEntry, 0, len(opt.Options))
			removedCurrent := false
			for _, entry := range opt.Options {
				if ValueExceedsPermissionCeiling(entry.Value, entry.Name, entry.Description, ceiling) {
					if cp.CurrentValue != "" && entry.Value == cp.CurrentValue {
						removedCurrent = true
					}
					continue
				}
				filtered = append(filtered, entry)
			}
			cp.Options = filtered
			if cp.CurrentValue != "" && !slices.ContainsFunc(filtered, func(e ConfigOptionEntry) bool {
				return e.Value == cp.CurrentValue
			}) {
				if removedCurrent || ValueExceedsPermissionCeiling(cp.CurrentValue, "", "", ceiling) {
					cp.CurrentValue = ""
				}
			}
		} else if cp.CurrentValue != "" && ValueExceedsPermissionCeiling(cp.CurrentValue, "", "", ceiling) {
			cp.CurrentValue = ""
		}
		out = append(out, cp)
	}
	return out
}
