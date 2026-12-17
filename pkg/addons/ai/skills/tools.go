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

package skills

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// The two tools every agent finds skills with, whatever it is doing: one to
// search the workspace's catalog and one to read a skill or a file of it.
// The workspace's MCP endpoint and the agents engine serve them under the
// same names, with the same input and output, from the same Resolve
// catalog. No skill is in a turn's context until one of them puts it there.
const (
	// SearchToolName searches the catalog.
	SearchToolName = "skills_search"
	// ReadToolName reads one skill, or one of its files.
	ReadToolName = "skills_read"

	// SearchToolDescription and ReadToolDescription are what a model reads.
	SearchToolDescription = "Search the workspace's skills: reusable instructions from the platform, the bound add-ons and the workspace itself. " +
		"Call it before creating or redesigning content, with a few words of what you are about to do and, when you know them, tags (such as slides, documents, sheets, design, writing, ui, code). " +
		"It returns each match's id, description, tags and files; read one with skills_read."
	ReadToolDescription = "Read one skill by its id from skills_search: its instructions, and the names of its files. With path, read one of those files instead."

	// SearchToolSchema and ReadToolSchema are the tools' input schemas.
	SearchToolSchema = `{"type":"object","properties":{` +
		`"query":{"type":"string","description":"Words describing the task, matched against names, descriptions, tags and headings."},` +
		`"tags":{"type":"array","items":{"type":"string"},"description":"Only skills carrying any of these tags."},` +
		`"source":{"type":"string","enum":["platform","addon","user"],"description":"Only skills of this source."},` +
		`"limit":{"type":"integer","minimum":1,"maximum":25,"description":"How many to return (default 8)."}` +
		`},"additionalProperties":false}`
	ReadToolSchema = `{"type":"object","properties":{` +
		`"id":{"type":"string","minLength":1,"description":"The skill's id, from skills_search."},` +
		`"path":{"type":"string","description":"One of the skill's files, to read it instead of the instructions."},` +
		`"offset":{"type":"integer","minimum":0,"description":"Byte offset into the file, for a long one."},` +
		`"limit":{"type":"integer","minimum":1,"description":"Bytes of the file to return."}` +
		`},"required":["id"],"additionalProperties":false}`

	// DefaultSearchLimit and MaxSearchLimit bound one search's answer.
	DefaultSearchLimit = 8
	MaxSearchLimit     = 25
)

// SearchInput is skills_search's input.
type SearchInput struct {
	Query  string   `json:"query,omitempty" jsonschema:"words describing the task, matched against names, descriptions, tags and headings"`
	Tags   []string `json:"tags,omitempty" jsonschema:"only skills carrying any of these tags"`
	Source string   `json:"source,omitempty" jsonschema:"only skills of this source: platform, addon or user"`
	Limit  int      `json:"limit,omitempty" jsonschema:"how many to return (default 8, at most 25)"`
}

// Summary is one skill as a search answers it: enough to decide whether to
// read it, and nothing of its body.
type Summary struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Source      string   `json:"source"`
	Tags        []string `json:"tags"`
	Files       []string `json:"files"`
}

// SearchOutput is skills_search's output. Total counts every match, of which
// Skills is the best Limit.
type SearchOutput struct {
	Skills []Summary `json:"skills"`
	Total  int       `json:"total"`
}

// ReadInput is skills_read's input.
type ReadInput struct {
	ID     string `json:"id" jsonschema:"the skill's id, from skills_search"`
	Path   string `json:"path,omitempty" jsonschema:"one of the skill's files, to read it instead of the instructions"`
	Offset int64  `json:"offset,omitempty" jsonschema:"byte offset into the file, for a long one"`
	Limit  int    `json:"limit,omitempty" jsonschema:"bytes of the file to return"`
}

// ReadOutput is skills_read's output: the skill (name, description, source,
// tags, files and content, its instructions), or with a path the file
// (path, content, size, offset and where to read on from).
type ReadOutput struct {
	ID          string   `json:"id"`
	Name        string   `json:"name,omitempty"`
	Description string   `json:"description,omitempty"`
	Source      string   `json:"source,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Files       []string `json:"files,omitempty"`
	Path        string   `json:"path,omitempty"`
	Content     string   `json:"content"`
	Size        int64    `json:"size,omitempty"`
	Offset      int64    `json:"offset,omitempty"`
	NextOffset  int64    `json:"nextOffset,omitempty"`
	Truncated   bool     `json:"truncated,omitempty"`
}

// Summarize is entry as a search answers it.
func Summarize(entry Entry) Summary {
	tags := append([]string{}, entry.Tags...)
	return Summary{ID: entry.QualifiedName, Name: entry.Name, Description: entry.Description, Source: entry.Source(), Tags: tags, Files: entry.ResourcePaths()}
}

// SearchTool answers skills_search from the snapshot's enabled entries.
func (s Snapshot) SearchTool(in SearchInput) (SearchOutput, error) {
	source := strings.TrimSpace(in.Source)
	switch source {
	case "", SourcePlatform, SourceAddon, SourceUser:
	default:
		return SearchOutput{}, fmt.Errorf("source must be %s, %s or %s", SourcePlatform, SourceAddon, SourceUser)
	}
	limit := in.Limit
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	if limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}
	out := SearchOutput{Skills: []Summary{}}
	for _, entry := range s.Search(in.Query, in.Tags, 0) {
		if source != "" && entry.Source() != source {
			continue
		}
		out.Total++
		if len(out.Skills) < limit {
			out.Skills = append(out.Skills, Summarize(entry))
		}
	}
	return out, nil
}

// ReadTool answers skills_read from the snapshot's enabled entries: a skill
// the workspace has off is not there.
func (s Snapshot) ReadTool(ctx context.Context, in ReadInput) (ReadOutput, error) {
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return ReadOutput{}, errors.New("skills_read requires id")
	}
	entry, err := s.Get(id)
	if err != nil || !entry.Enabled {
		return ReadOutput{}, fmt.Errorf("skill %q is not available; find one with skills_search", id)
	}
	resourcePath := strings.TrimSpace(in.Path)
	if resourcePath == "" {
		summary := Summarize(entry)
		return ReadOutput{
			ID: summary.ID, Name: summary.Name, Description: summary.Description, Source: summary.Source,
			Tags: summary.Tags, Files: summary.Files, Content: strings.TrimSpace(entry.Content),
		}, nil
	}
	read, err := s.ReadResource(ctx, entry.QualifiedName, resourcePath, ResourceReadOptions{Offset: in.Offset, Limit: in.Limit})
	if err != nil {
		if errors.Is(err, ErrResourceNotFound) {
			return ReadOutput{}, fmt.Errorf("skill %q has no file %q; its files are: %s", entry.QualifiedName, resourcePath, strings.Join(entry.ResourcePaths(), ", "))
		}
		return ReadOutput{}, fmt.Errorf("reading %q of skill %q: %w", resourcePath, entry.QualifiedName, err)
	}
	return ReadOutput{
		ID: entry.QualifiedName, Path: read.Path, Content: string(read.Content),
		Size: read.Size, Offset: read.Offset, NextOffset: read.NextOffset, Truncated: read.Truncated,
	}, nil
}
