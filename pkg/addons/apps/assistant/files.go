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

package assistant

// The working-copy tools, ported from v1 (assistant_tool_registry.go,
// assistant_eino_filesystem.go). ls, glob and grep are eino's filesystem
// middleware on a read-only backend of the working copy; read_file is the
// add-on's own, because its result carries the opaque version a whole-file
// mutation must present; and every mutation is a tools.Tool with effect
// write, so the approver and the ledger wrap it and a resumed turn never
// writes twice. A mutation that changed something marks its paths
// uncommitted on the Project's ledger, under the turn's attribution, which
// the Project reconciler commits, and schedules a development sync.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	einofilesystem "github.com/cloudwego/eino/adk/middlewares/filesystem"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// The working-copy tools' names.
const (
	toolLS         = "ls"
	toolReadFile   = "read_file"
	toolGlob       = "glob"
	toolGrep       = "grep"
	toolCreateFile = "create_file"
	toolReplace    = "replace_file"
	toolEditFile   = "edit_file"
	toolDeleteFile = "delete_file"
	toolMoveFile   = "move_file"
)

// readLineCap is the most lines one read_file returns.
const readLineCap = 2000

var (
	lsDescription = `Lists files and directories in the current App Studio project, filtering by a project-relative path. Use "." to list the project root.

Usage:
- The ls tool returns all files and directories in the specified project directory.
- Use it for exploring the project and finding the right file when the relevant path is not already known.
- If a prior result or the task already identifies a relevant file, read that file directly instead of listing its directory first.`
	readDescription = `Reads a project-relative file from the current App Studio project. The App Studio read_file tool returns structured JSON with bounded content, a complete flag, and an opaque version when the requested range contains the complete file.`
	globDescription = `Fast file pattern matching for the current App Studio project.
- Pattern and the optional path are project-relative.
- Supports glob patterns like "**/*.js" or "src/**/*.ts".
- Use this tool when you need to find files by name patterns.
- You can call multiple tools in a single response. Batch independent searches that are potentially useful.`
	grepDescription = `Searches project-relative files for a specific content location when the relevant file or definition is not already known.

Usage:
- Use grep only to answer a concrete unresolved question. If prior tool results already answer that question, use them instead of searching again.
- The optional path may identify either a project-relative file or directory.
- Narrow the search to the most relevant project-relative path, file glob, or language type.
- Pattern uses regex syntax, such as "log.*Error" or "function\\s+\\w+".
- Output modes: "content" shows matching lines, "files_with_matches" shows only file paths, and "count" shows match counts.
- By default patterns match within single lines only. For cross-line patterns, use multiline: true.`
	filesystemInstruction = `Read known relevant files directly. Use glob only when the filename is unknown, and use grep only when the location of specific content is unknown. Batch independent workspace reads and targeted searches in one model response; use sequential reads only when a later range depends on an earlier result. Treat a successful search as evidence to act on: after the current question and relevant edit locations are understood, advance to the next action allowed by the current turn policy instead of launching more searches. Do not search again for evidence already available in prior tool results. Prefer one explicit limit=2000 read for reasonably sized source files that fit within that cap. For replace_file, delete_file, and move_file, the complete UTF-8 text source must fit in one read result before the mutation. Binary files may be deleted or moved using a complete versioned read. For edit_file, a separate read and expectedVersion are optional because the tool matches oldString against the current file under the workspace mutation lock. These search tools are read-only and limited to the current App Studio project.`
)

// filesystem is eino's filesystem middleware on the working copy: ls, glob
// and grep, read-only. Its own read_file is disabled for the add-on's.
func filesystem(files *workspace.FileStore, scope workspace.Scope) (*einofilesystem.MiddlewareConfig, error) {
	backend, err := workspace.NewEinoReadOnlyBackend(files, scope)
	if err != nil {
		return nil, err
	}
	return &einofilesystem.MiddlewareConfig{
		Backend:             backend,
		LsToolConfig:        &einofilesystem.ToolConfig{Desc: &lsDescription},
		ReadFileToolConfig:  &einofilesystem.ToolConfig{Disable: true},
		GlobToolConfig:      &einofilesystem.ToolConfig{Desc: &globDescription},
		GrepToolConfig:      &einofilesystem.ToolConfig{Desc: &grepDescription},
		WriteFileToolConfig: &einofilesystem.ToolConfig{Disable: true},
		EditFileToolConfig:  &einofilesystem.ToolConfig{Disable: true},
		CustomSystemPrompt:  &filesystemInstruction,
	}, nil
}

// fileTools is one turn's working-copy tools.
type fileTools struct {
	files *workspace.FileStore
	scope workspace.Scope
	// ctx carries what every working-copy call needs on its context: the
	// Project's ledger, and the turn the change is attributed to.
	ctx func(context.Context) context.Context
	// changed is told the paths a mutation changed, once, after they are
	// recorded uncommitted.
	changed func(ctx context.Context)
}

// tools are read_file and, unless readOnly, the mutations.
func (f *fileTools) tools(readOnly bool) []tools.Tool {
	out := []tools.Tool{f.readFile()}
	if readOnly {
		return out
	}
	return append(out, f.createFile(), f.replaceFile(), f.editFile(), f.deleteFile(), f.moveFile())
}

// readResult is read_file's answer, v1's shape.
type readResult struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Size      int64  `json:"size"`
	Version   string `json:"version,omitempty"`
	Complete  bool   `json:"complete"`
	Truncated bool   `json:"truncated,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
	Offset    int    `json:"offset"`
	Limit     int    `json:"limit"`
}

func (f *fileTools) readFile() tools.Tool {
	return tools.Tool{
		Name:        toolReadFile,
		Description: readDescription + " Reads up to 2000 lines from offset (one-based). A complete read (the whole file in one result) carries version; partial or ranged reads do not authorize whole-file mutations. Before replacing, deleting, or moving an existing file, perform one complete read in an earlier response; edit_file needs no separate read.",
		Schema:      json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{"file_path":{"type":"string","minLength":1,"maxLength":%d},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1,"maximum":%d}},"required":["file_path"],"additionalProperties":false}`, workspace.MaxProjectPathBytes, readLineCap)),
		Effect:      assistant.ToolRead,
		Approval:    tools.ApprovalNever,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				FilePath string `json:"file_path"`
				Offset   int    `json:"offset"`
				Limit    int    `json:"limit"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return "", err
			}
			if strings.TrimSpace(args.FilePath) == "" {
				return "", errors.New("read_file requires file_path")
			}
			// Clamped, not refused: a model that over-asks to read a file
			// whole still gets a complete read when it fits under the cap.
			offset, limit := max(args.Offset, 1), args.Limit
			if limit < 1 || limit > readLineCap {
				limit = readLineCap
			}
			file, err := f.files.ReadFile(f.ctx(ctx), f.scope, workspace.ReadOptions{Path: args.FilePath, MaxBytes: workspace.MaxReadMaxBytes})
			if err != nil {
				return "", err
			}
			result := readResult{Path: file.Path, Size: file.Size, Truncated: file.Truncated, Binary: file.Binary, Offset: offset, Limit: limit}
			if file.Binary {
				// A binary read shows no content; its version covers the
				// whole file, so it identifies it for delete and move.
				result.Complete = file.Version != ""
			} else {
				lines := strings.Split(file.Content, "\n")
				if start := offset - 1; start < len(lines) {
					result.Content = strings.Join(lines[start:min(start+limit, len(lines))], "\n")
				}
				result.Complete = !file.Truncated && offset == 1 && limit >= len(lines)
			}
			if result.Complete {
				result.Version = file.Version
			}
			return sourceJSON(result)
		},
	}
}

func (f *fileTools) createFile() tools.Tool {
	return f.mutation(toolCreateFile,
		"Create one new bounded UTF-8 project-relative file. Creation is always create-only; if the target exists, use replace_file with the complete read version or edit_file with an exact oldString.",
		fmt.Sprintf(`{"type":"object","properties":{"path":{"type":"string","minLength":1,"maxLength":%d},"content":{"type":"string","maxLength":%d}},"required":["path","content"],"additionalProperties":false}`, workspace.MaxProjectPathBytes, workspace.MaxWriteBytes),
		func(ctx context.Context, raw json.RawMessage) (workspace.MutationResult, error) {
			var args struct{ Path, Content string }
			if err := decodeArgs(raw, &args); err != nil {
				return workspace.MutationResult{}, err
			}
			if strings.TrimSpace(args.Path) == "" {
				return workspace.MutationResult{}, errors.New("create_file requires path")
			}
			return f.files.CreateFile(ctx, f.scope, workspace.CreateOptions{Path: args.Path, Content: args.Content})
		})
}

func (f *fileTools) replaceFile() tools.Tool {
	return f.mutation(toolReplace,
		"Replace one complete bounded UTF-8 project-relative file atomically. The current file's full contents must have been shown by read_file in an earlier model response; expectedVersion must match that read. For a targeted change to a large file, use edit_file with an exact oldString/newString match instead.",
		fmt.Sprintf(`{"type":"object","properties":{"path":{"type":"string","minLength":1,"maxLength":%d},"content":{"type":"string","maxLength":%d},"expectedVersion":{"type":"string","minLength":1,"maxLength":%d}},"required":["path","content","expectedVersion"],"additionalProperties":false}`, workspace.MaxProjectPathBytes, workspace.MaxWriteBytes, workspace.MaxFileVersionBytes),
		func(ctx context.Context, raw json.RawMessage) (workspace.MutationResult, error) {
			var args struct{ Path, Content, ExpectedVersion string }
			if err := decodeArgs(raw, &args); err != nil {
				return workspace.MutationResult{}, err
			}
			return f.files.ReplaceFile(ctx, f.scope, workspace.ReplaceOptions{Path: args.Path, Content: args.Content, ExpectedVersion: authoritativeVersion(ctx, args.ExpectedVersion)})
		})
}

func (f *fileTools) editFile() tools.Tool {
	return f.mutation(toolEditFile,
		"Edit one existing UTF-8 project file using an exact oldString replacement. The tool reads the current file under the workspace mutation lock, so a separate read is optional. JSON arguments are decoded once: oldString and newString must contain the exact source characters, with no added escaping. oldString must match exactly once unless replaceAll is true; stale or ambiguous matches fail without changing the file.",
		fmt.Sprintf(`{"type":"object","properties":{"path":{"type":"string","minLength":1,"maxLength":%d},"oldString":{"type":"string","minLength":1,"maxLength":%d},"newString":{"type":"string","maxLength":%d},"replaceAll":{"type":"boolean"},"expectedVersion":{"type":"string","minLength":1,"maxLength":%d}},"required":["path","oldString","newString"],"additionalProperties":false}`, workspace.MaxProjectPathBytes, workspace.MaxWriteBytes, workspace.MaxWriteBytes, workspace.MaxFileVersionBytes),
		func(ctx context.Context, raw json.RawMessage) (workspace.MutationResult, error) {
			var args struct {
				Path, OldString, NewString, ExpectedVersion string
				ReplaceAll                                  bool
			}
			if err := decodeArgs(raw, &args); err != nil {
				return workspace.MutationResult{}, err
			}
			opts := workspace.EditOptions{Path: args.Path, OldString: args.OldString, NewString: args.NewString, ReplaceAll: args.ReplaceAll,
				ExpectedVersion: authoritativeVersion(ctx, "")}
			if opts.ExpectedVersion == "" {
				return f.files.EditFileCurrent(ctx, f.scope, opts)
			}
			return f.files.EditFile(ctx, f.scope, opts)
		})
}

func (f *fileTools) deleteFile() tools.Tool {
	return f.mutation(toolDeleteFile,
		"Delete one existing project-relative file. A UTF-8 text file's full contents must have been shown by read_file in an earlier model response; a complete binary read may identify the file by version. expectedVersion must match that read; stale, missing, or unsafe targets fail closed.",
		fmt.Sprintf(`{"type":"object","properties":{"path":{"type":"string","minLength":1,"maxLength":%d},"expectedVersion":{"type":"string","minLength":1,"maxLength":%d}},"required":["path","expectedVersion"],"additionalProperties":false}`, workspace.MaxProjectPathBytes, workspace.MaxFileVersionBytes),
		func(ctx context.Context, raw json.RawMessage) (workspace.MutationResult, error) {
			var args struct{ Path, ExpectedVersion string }
			if err := decodeArgs(raw, &args); err != nil {
				return workspace.MutationResult{}, err
			}
			return f.files.DeleteFile(ctx, f.scope, workspace.DeleteOptions{Path: args.Path, ExpectedVersion: authoritativeVersion(ctx, args.ExpectedVersion)})
		})
}

func (f *fileTools) moveFile() tools.Tool {
	return f.mutation(toolMoveFile,
		"Move one existing project-relative file to a new project-relative path. A UTF-8 text source's full contents must have been shown by read_file in an earlier model response; a complete binary read may identify the source by version. expectedVersion must match that read, and the destination must not exist.",
		fmt.Sprintf(`{"type":"object","properties":{"sourcePath":{"type":"string","minLength":1,"maxLength":%d},"destinationPath":{"type":"string","minLength":1,"maxLength":%d},"expectedVersion":{"type":"string","minLength":1,"maxLength":%d}},"required":["sourcePath","destinationPath","expectedVersion"],"additionalProperties":false}`, workspace.MaxProjectPathBytes, workspace.MaxProjectPathBytes, workspace.MaxFileVersionBytes),
		func(ctx context.Context, raw json.RawMessage) (workspace.MutationResult, error) {
			var args struct{ SourcePath, DestinationPath, ExpectedVersion string }
			if err := decodeArgs(raw, &args); err != nil {
				return workspace.MutationResult{}, err
			}
			return f.files.MoveFile(ctx, f.scope, workspace.MoveOptions{SourcePath: args.SourcePath, DestinationPath: args.DestinationPath, ExpectedVersion: authoritativeVersion(ctx, args.ExpectedVersion)})
		})
}

// mutation is a working-copy write: it runs mutate on the call's context
// with the ledger and the turn's attribution, records what it changed as
// uncommitted, and answers with the mutation's result.
func (f *fileTools) mutation(name, description, schema string, mutate func(context.Context, json.RawMessage) (workspace.MutationResult, error)) tools.Tool {
	return tools.Tool{
		Name: name, Description: description, Schema: json.RawMessage(schema),
		Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			ctx = f.ctx(ctx)
			result, err := mutate(ctx, raw)
			if err != nil {
				return "", err
			}
			if result.Changed {
				if paths := changedPaths(result); len(paths) > 0 {
					if _, err := f.files.AddUncommittedPaths(ctx, f.scope, paths); err != nil {
						// The bytes are written: say so, and that the commit
						// will not see them until another change records them.
						return "", fmt.Errorf("%s changed %s, but recording it for the next commit failed: %w", name, strings.Join(paths, ", "), err)
					}
				}
				f.changed(ctx)
			}
			return sourceJSON(result)
		},
	}
}

// changedPaths is every path a mutation wrote or removed.
func changedPaths(r workspace.MutationResult) []string {
	var out []string
	for _, p := range append([]string{r.Path, r.PreviousPath}, r.Paths...) {
		if p != "" {
			out = append(out, p)
		}
	}
	for _, file := range r.Files {
		out = append(out, changedPaths(file)...)
	}
	return out
}

// decodeArgs reads a call's arguments strictly: an argument the tool does
// not know is a mistake the model should hear about.
func decodeArgs(raw json.RawMessage, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return fmt.Errorf("arguments: %w", err)
	}
	return nil
}

// sourceJSON is a result as the model reads it: JSON without HTML escaping,
// so source text reads as written.
func sourceJSON(v any) (string, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}
