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

package actionfeed

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// summaryLimit bounds a result summary.
const summaryLimit = 1000

// Summarize is a short account of a call's result: counts, statuses and the
// file change, the form the action row reads its counts from.
func Summarize(name, result string) string {
	result = strings.TrimSpace(result)
	if result == "" {
		return ""
	}
	switch baseName(name) {
	case toolLoadSkill:
		return "skill loaded"
	case toolReadSkillResource:
		return "skill resource read"
	case toolReadFile:
		return "file read"
	case toolLS, toolGlob:
		return fmt.Sprintf("%d path(s)", nonEmptyLines(result))
	case toolGrep:
		return fmt.Sprintf("%d result line(s)", grepLines(result))
	}
	decoded := map[string]any{}
	if json.Unmarshal([]byte(result), &decoded) == nil {
		switch baseName(name) {
		case toolCommitFiles, toolCommitProjectFiles:
			var parts []string
			if sha := stringArg(decoded["commitSHA"]); sha != "" {
				if len(sha) > 12 {
					sha = sha[:12]
				}
				parts = append(parts, "commit "+sha)
			} else if request := stringArg(decoded["name"]); request != "" {
				parts = append(parts, "request "+request)
			}
			if phase := stringArg(decoded["phase"]); phase != "" {
				parts = append(parts, "phase "+phase)
			}
			if branch := stringArg(decoded["branch"]); branch != "" {
				parts = append(parts, "branch "+branch)
			}
			if files := stringList(decoded["files"]); len(files) > 0 {
				parts = append(parts, fmt.Sprintf("%d file(s): %s", len(files), list(files, 5)))
			}
			if len(parts) > 0 {
				return clip(strings.Join(parts, "; "))
			}
		case toolPlanProjectChanges:
			var parts []string
			if summary := stringArg(decoded["summary"]); summary != "" {
				parts = append(parts, summary)
			}
			if steps, ok := decoded["steps"].([]any); ok && len(steps) > 0 {
				parts = append(parts, fmt.Sprintf("%d step(s)", len(steps)))
			}
			if files := stringList(decoded["files"]); len(files) > 0 {
				parts = append(parts, fmt.Sprintf("%d file(s): %s", len(files), list(files, 5)))
			}
			return clip(strings.Join(parts, "; "))
		case toolCheckProjectReadiness, toolPrepareProjectDeployment:
			var parts []string
			if status := stringArg(decoded["status"]); status != "" {
				parts = append(parts, "status "+status)
			}
			if checks := stringList(decoded["recommendedChecks"]); len(checks) > 0 {
				parts = append(parts, "checks "+list(checks, 4))
			}
			if files := stringList(decoded["files"]); len(files) > 0 {
				parts = append(parts, fmt.Sprintf("%d file(s): %s", len(files), list(files, 5)))
			}
			return clip(strings.Join(parts, "; "))
		case toolGetRuntimeStatus, toolGetPreviewURL, toolRestartRuntime, toolSetRuntimeEnv:
			var parts []string
			if status := stringArg(decoded["status"]); status != "" {
				parts = append(parts, "status "+status)
			}
			if url := stringArg(decoded["previewURL"]); url != "" {
				parts = append(parts, "preview "+url)
			}
			if blockers := stringList(decoded["blockers"]); len(blockers) > 0 {
				parts = append(parts, "blockers "+list(blockers, 3))
			}
			return clip(strings.Join(parts, "; "))
		case toolExecCommand:
			if summary := stringArg(decoded["summary"]); summary != "" {
				return clip(summary)
			}
			if status := stringArg(decoded["status"]); status != "" {
				return "command " + status
			}
		case toolInspectPreview:
			if summary := stringArg(decoded["summary"]); summary != "" {
				return clip(summary)
			}
			if status := stringArg(decoded["status"]); status != "" {
				return "preview inspection " + status
			}
		case toolGetRuntimeLogs:
			if lines := stringList(decoded["lines"]); len(lines) > 0 {
				return fmt.Sprintf("%d log line(s)", len(lines))
			}
			if summary := stringArg(decoded["summary"]); summary != "" {
				return clip(summary)
			}
		case toolAskFollowUp:
			if answer := stringArg(decoded["answer"]); answer != "" {
				return clip("answered: " + answer)
			}
		case toolCreateFile, toolReplaceFile, toolEditFile, toolDeleteFile, toolMoveFile, toolImportAttachment, toolDownloadFile:
			return mutationSummary(decoded)
		}
		if message := stringArg(decoded["message"]); message != "" {
			return clip(message)
		}
	}
	return clip(strings.TrimSpace(strings.Split(result, "\n")[0]))
}

func mutationSummary(decoded map[string]any) string {
	var parts []string
	if status := stringArg(decoded["status"]); status != "" {
		parts = append(parts, "status "+status)
	}
	if op := stringArg(decoded["operation"]); op != "" {
		parts = append(parts, op)
	}
	if path := stringArg(decoded["path"]); path != "" {
		parts = append(parts, path)
	}
	if paths := stringList(decoded["paths"]); len(paths) > 0 {
		parts = append(parts, fmt.Sprintf("%d path(s): %s", len(paths), list(paths, 5)))
	}
	for _, field := range []struct{ key, format string }{
		{"size", "%d bytes"}, {"replacements", "%d replacement(s)"}, {"additions", "+%d"}, {"deletions", "-%d"},
	} {
		if n, ok := decoded[field.key].(float64); ok {
			parts = append(parts, fmt.Sprintf(field.format, int64(n)))
		}
	}
	if message := stringArg(decoded["message"]); message != "" {
		parts = append(parts, message)
	}
	return clip(strings.Join(parts, "; "))
}

func nonEmptyLines(value string) int {
	value = strings.TrimSpace(value)
	if value == "" || value == "No files found" || value == "No matches found" {
		return 0
	}
	count := 0
	for _, line := range strings.Split(value, "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

var (
	// grepFilesHeader is the files-mode header, "Found 3 files".
	grepFilesHeader = regexp.MustCompile(`^Found (\d+) (file|files)$`)
	// grepCountTrailer is the count-mode trailer, "Found 7 total
	// occurrences across 2 files.".
	grepCountTrailer = regexp.MustCompile(`^Found (\d+) total (occurrence|occurrences) across (\d+) (file|files)\.$`)
)

// grepLines counts a grep result: its header or trailer count when it has
// one (the plural agreeing with the number), else its lines.
func grepLines(value string) int {
	value = strings.TrimSpace(value)
	if value == "" || value == "No matches found" || value == "No files found" {
		return 0
	}
	lines := strings.Split(value, "\n")
	if m := grepFilesHeader.FindStringSubmatch(strings.Join(strings.Fields(lines[0]), " ")); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && (n == 1) == (m[2] == "file") {
			return n
		}
	}
	if m := grepCountTrailer.FindStringSubmatch(strings.Join(strings.Fields(lines[len(lines)-1]), " ")); m != nil {
		n, err := strconv.Atoi(m[1])
		files, filesErr := strconv.Atoi(m[3])
		if err == nil && filesErr == nil && (n == 1) == (m[2] == "occurrence") && (files == 1) == (m[4] == "file") {
			return n
		}
	}
	return nonEmptyLines(value)
}

func list(values []string, limit int) string {
	if limit <= 0 || len(values) <= limit {
		return strings.Join(values, ", ")
	}
	return strings.Join(values[:limit], ", ") + fmt.Sprintf(", +%d more", len(values)-limit)
}

func clip(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= summaryLimit {
		return value
	}
	return boundedField(value, summaryLimit-3) + "..."
}
