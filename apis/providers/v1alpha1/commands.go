// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package v1alpha1

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	maxProviderUICommands        = 8
	maxProviderCommandNameLen    = 64
	maxProviderCommandTitleLen   = 40
	maxProviderCommandDescLen    = 120
	maxProviderCommandKeywords   = 8
	maxProviderCommandKeywordLen = 24
	maxProviderCommandSubPathLen = 128
	maxProviderCommandHashLen    = 256
)

var commandNamePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// ValidateProviderUICommands validates the action commands declared under
// spec.serving.ui.commands against the provider's export surface.
func ValidateProviderUICommands(ui *ProviderUI, export *ProviderExport) error {
	if ui == nil || len(ui.Commands) == 0 {
		return nil
	}
	if len(ui.Commands) > maxProviderUICommands {
		return fmt.Errorf("spec.serving.ui.commands declares %d commands (max %d)", len(ui.Commands), maxProviderUICommands)
	}
	exportedResources := make(map[string]struct{})
	if export != nil {
		for _, r := range export.Resources {
			if r.Name != "" {
				exportedResources[r.Name] = struct{}{}
			}
		}
	}
	seenNames := make(map[string]struct{}, len(ui.Commands))
	for i, cmd := range ui.Commands {
		if cmd.Name == "" || len(cmd.Name) > maxProviderCommandNameLen || !commandNamePattern.MatchString(cmd.Name) {
			return fmt.Errorf("spec.serving.ui.commands[%d].name %q must be kebab-case (1-%d chars)", i, cmd.Name, maxProviderCommandNameLen)
		}
		if _, dup := seenNames[cmd.Name]; dup {
			return fmt.Errorf("spec.serving.ui.commands[%d].name %q is declared twice", i, cmd.Name)
		}
		seenNames[cmd.Name] = struct{}{}

		title := strings.TrimSpace(cmd.Title)
		if title == "" || utf8.RuneCountInString(cmd.Title) > maxProviderCommandTitleLen {
			return fmt.Errorf("spec.serving.ui.commands[%q].title must be 1-%d characters", cmd.Name, maxProviderCommandTitleLen)
		}
		if utf8.RuneCountInString(cmd.Description) > maxProviderCommandDescLen {
			return fmt.Errorf("spec.serving.ui.commands[%q].description exceeds %d characters", cmd.Name, maxProviderCommandDescLen)
		}
		if len(cmd.Keywords) > maxProviderCommandKeywords {
			return fmt.Errorf("spec.serving.ui.commands[%q].keywords exceeds %d items", cmd.Name, maxProviderCommandKeywords)
		}
		for j, kw := range cmd.Keywords {
			trimmed := strings.TrimSpace(kw)
			if trimmed == "" || utf8.RuneCountInString(kw) > maxProviderCommandKeywordLen {
				return fmt.Errorf("spec.serving.ui.commands[%q].keywords[%d] must be 1-%d characters", cmd.Name, j, maxProviderCommandKeywordLen)
			}
		}
		if len(cmd.SubPath) > maxProviderCommandSubPathLen {
			return fmt.Errorf("spec.serving.ui.commands[%q].subPath exceeds %d characters", cmd.Name, maxProviderCommandSubPathLen)
		}
		if strings.ContainsAny(cmd.SubPath, "?#") || strings.Contains(cmd.SubPath, "..") {
			return fmt.Errorf("spec.serving.ui.commands[%q].subPath %q must not contain ?, #, or ..", cmd.Name, cmd.SubPath)
		}
		if cmd.Hash != "" {
			if !strings.HasPrefix(cmd.Hash, "/") || len(cmd.Hash) > maxProviderCommandHashLen || strings.ContainsAny(cmd.Hash, "?#") {
				return fmt.Errorf("spec.serving.ui.commands[%q].hash %q must start with '/', be <= %d chars, and omit query or fragment", cmd.Name, cmd.Hash, maxProviderCommandHashLen)
			}
		}
		if cmd.ForEach != "" {
			if _, ok := exportedResources[cmd.ForEach]; !ok {
				return fmt.Errorf("spec.serving.ui.commands[%q].forEach %q does not match any resource in spec.export.resources", cmd.Name, cmd.ForEach)
			}
		} else {
			if strings.Contains(cmd.Title, "{name}") || strings.Contains(cmd.SubPath, "{name}") || strings.Contains(cmd.Hash, "{name}") {
				return fmt.Errorf("spec.serving.ui.commands[%q] uses {name} placeholder without forEach", cmd.Name)
			}
		}
	}
	return nil
}
