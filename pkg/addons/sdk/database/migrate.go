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

package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/lib/pq"
	"k8s.io/klog/v2"
)

// migrationsTable records the migrations applied to a schema: their version,
// name and a checksum of their content.
const migrationsTable = "railgrid_migrations"

// policyName is the row-level security policy every table with a workspace
// column gets.
const policyName = "railgrid_workspace"

// workspaceIDColumn is checked to give an actionable rename hint when an
// author writes workspace_id instead of workspace.
const workspaceIDColumn = "workspace_id"

// railgridDirective matches any line comment starting with "railgrid:" so
// malformed or misspelled directives fail loudly instead of being ignored.
var railgridDirective = regexp.MustCompile(`(?i)^[ \t]*railgrid:`)

// unscopedDirective is the SQL line comment prefix that opts a table out of
// requiring a workspace column.
var unscopedDirective = regexp.MustCompile(`(?i)^[ \t]*railgrid:unscoped(?:[ \t]+(.*)|[ \t]*)$`)

// migrationName is "<version>_<name>.sql": digits, then a name. A migration
// is known by its file name without .sql.
var migrationName = regexp.MustCompile(`^([0-9]+)_([a-z0-9_]+)\.sql$`)

type tableRef struct {
	schema string // empty when unqualified
	name   string
}

func (r tableRef) String() string {
	if r.schema != "" {
		return r.schema + "." + r.name
	}
	return r.name
}

type unscopedSet struct {
	names     map[string]bool
	qualified map[string]bool
}

func newUnscopedSet() unscopedSet {
	return unscopedSet{
		names:     map[string]bool{},
		qualified: map[string]bool{},
	}
}

func (s unscopedSet) add(ref tableRef) {
	if ref.schema == "" {
		s.names[ref.name] = true
		return
	}
	s.qualified[ref.schema+"\x00"+ref.name] = true
}

func (s unscopedSet) matches(ref tableRef) bool {
	if s.names[ref.name] {
		return true
	}
	schema := ref.schema
	if schema == "" {
		schema = "public"
	}
	return s.qualified[schema+"\x00"+ref.name]
}

type migration struct {
	version  int64
	name     string
	sql      string
	checksum string
	unscoped []tableRef
}

// CheckMigrations reports what is wrong with migrations, as the add-on
// would when it starts: a file of another name, two of one version, one that
// is empty, or a CREATE TABLE missing the workspace column (unless opted out
// with "-- railgrid:unscoped <table_name>" or WithUnscopedTables). An add-on's
// tests call it, so that a mistake fails `go test` rather than the running
// add-on.
func CheckMigrations(migrations fs.FS, extra ...Option) error {
	var opts Options
	for _, opt := range extra {
		if opt != nil {
			opt(&opts)
		}
	}
	ms, err := readMigrations(migrations)
	if err != nil {
		return err
	}
	return lintMigrations(ms, opts.UnscopedTables)
}

func readMigrations(files fs.FS) ([]migration, error) {
	if files == nil {
		return nil, nil
	}
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, fmt.Errorf("reading the migrations: %w", err)
	}
	var out []migration
	versions := map[int64]string{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := migrationName.FindStringSubmatch(entry.Name())
		if match == nil {
			return nil, fmt.Errorf("migration %s: a migration is named <version>_<name>.sql, such as 0001_create_entries.sql (lowercase letters, digits and _)", entry.Name())
		}
		version, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("migration %s: the version is a positive number", entry.Name())
		}
		if other, ok := versions[version]; ok {
			return nil, fmt.Errorf("migrations %s and %s have the same version %d", other, entry.Name(), version)
		}
		versions[version] = entry.Name()
		content, err := fs.ReadFile(files, entry.Name())
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(content)) == "" {
			return nil, fmt.Errorf("migration %s is empty", entry.Name())
		}
		parsed, err := scanMigrationSQL(entry.Name(), string(content))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(content)
		out = append(out, migration{
			version:  version,
			name:     strings.TrimSuffix(entry.Name(), ".sql"),
			sql:      string(content),
			checksum: hex.EncodeToString(sum[:]),
			unscoped: parsed.unscoped,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

type sqlTokenKind int

const (
	tokWord sqlTokenKind = iota
	tokQuotedIdent
	tokPunct
	tokString
	tokOther
)

type sqlToken struct {
	kind sqlTokenKind
	val  string
	norm string // lowercased for tokWord; preserved for tokQuotedIdent
}

type parsedMigrationSQL struct {
	tokens   []sqlToken
	unscoped []tableRef
}

func scanMigrationSQL(fileName, src string) (parsedMigrationSQL, error) {
	var out parsedMigrationSQL
	n := len(src)
	i := 0
	for i < n {
		c := src[i]
		// Whitespace.
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == '\v' {
			i++
			continue
		}
		// Line comment.
		if c == '-' && i+1 < n && src[i+1] == '-' {
			start := i + 2
			end := start
			for end < n && src[end] != '\n' {
				end++
			}
			body := strings.TrimSuffix(src[start:end], "\r")
			if m := unscopedDirective.FindStringSubmatch(body); m != nil {
				arg := strings.TrimSpace(m[1])
				if arg == "" {
					return out, fmt.Errorf("migration %s: railgrid:unscoped directive requires a table name", fileName)
				}
				ref, err := parseTableRefArg(arg)
				if err != nil {
					return out, fmt.Errorf("migration %s: invalid railgrid:unscoped directive %q: %w", fileName, arg, err)
				}
				out.unscoped = append(out.unscoped, ref)
			} else if railgridDirective.MatchString(body) {
				return out, fmt.Errorf("migration %s: unknown or malformed railgrid directive %q (expected %q)", fileName, strings.TrimSpace(body), "-- railgrid:unscoped <table_name>")
			}
			i = end
			continue
		}
		// Block comment (nested in Postgres).
		if c == '/' && i+1 < n && src[i+1] == '*' {
			depth := 1
			i += 2
			for i < n && depth > 0 {
				if src[i] == '/' && i+1 < n && src[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					depth--
					i += 2
					continue
				}
				i++
			}
			continue
		}
		// Single-quoted string literal.
		if c == '\'' {
			i = skipSingleQuoted(src, i+1, false)
			out.tokens = append(out.tokens, sqlToken{kind: tokString})
			continue
		}
		// Double-quoted identifier.
		if c == '"' {
			val, next, closed := readDoubleQuoted(src, i+1)
			if !closed {
				return out, fmt.Errorf("migration %s: unterminated double-quoted identifier", fileName)
			}
			i = next
			out.tokens = append(out.tokens, sqlToken{kind: tokQuotedIdent, val: val, norm: val})
			continue
		}
		// Dollar-quoted string literal ($$...$$ or $tag$...$tag$).
		if c == '$' {
			if tag, ok := matchDollarTag(src, i); ok {
				i += len(tag)
				if end := strings.Index(src[i:], tag); end >= 0 {
					i += end + len(tag)
				} else {
					i = n
				}
				out.tokens = append(out.tokens, sqlToken{kind: tokString})
				continue
			}
			out.tokens = append(out.tokens, sqlToken{kind: tokOther, val: "$"})
			i++
			continue
		}
		// Unquoted identifier or keyword (also handles E'...' escape strings).
		if isIdentStart(c) {
			if (c == 'E' || c == 'e') && i+1 < n && src[i+1] == '\'' {
				i = skipSingleQuoted(src, i+2, true)
				out.tokens = append(out.tokens, sqlToken{kind: tokString})
				continue
			}
			start := i
			i++
			for i < n && isIdentPart(src[i]) {
				i++
			}
			val := src[start:i]
			out.tokens = append(out.tokens, sqlToken{kind: tokWord, val: val, norm: strings.ToLower(val)})
			continue
		}
		// Punctuation.
		if c == '(' || c == ')' || c == ',' || c == ';' || c == '.' {
			s := src[i : i+1]
			out.tokens = append(out.tokens, sqlToken{kind: tokPunct, val: s, norm: s})
			i++
			continue
		}
		out.tokens = append(out.tokens, sqlToken{kind: tokOther, val: src[i : i+1]})
		i++
	}
	return out, nil
}

func skipSingleQuoted(src string, i int, escapeBackslash bool) int {
	n := len(src)
	for i < n {
		if escapeBackslash && src[i] == '\\' {
			i += 2
			continue
		}
		if src[i] == '\'' {
			if i+1 < n && src[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return n
}

func readDoubleQuoted(src string, i int) (string, int, bool) {
	n := len(src)
	var b strings.Builder
	for i < n {
		if src[i] == '"' {
			if i+1 < n && src[i+1] == '"' {
				b.WriteByte('"')
				i += 2
				continue
			}
			return b.String(), i + 1, true
		}
		b.WriteByte(src[i])
		i++
	}
	return b.String(), n, false
}

func matchDollarTag(src string, i int) (string, bool) {
	n := len(src)
	if i+1 >= n {
		return "", false
	}
	if src[i+1] == '$' {
		return "$$", true
	}
	if !isIdentStart(src[i+1]) {
		return "", false
	}
	j := i + 2
	for j < n && isIdentPart(src[j]) {
		j++
	}
	if j < n && src[j] == '$' {
		return src[i : j+1], true
	}
	return "", false
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c >= 0x80
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func parseTableRefArg(raw string) (tableRef, error) {
	parsed, err := scanMigrationSQL("directive", raw)
	if err != nil {
		return tableRef{}, err
	}
	ref, next, ok := parseTableRef(parsed.tokens, 0)
	if !ok {
		return tableRef{}, fmt.Errorf("expected table name")
	}
	if next < len(parsed.tokens) {
		return tableRef{}, fmt.Errorf("unexpected token %q after table name", parsed.tokens[next].val)
	}
	return ref, nil
}

func parseTableRef(tokens []sqlToken, idx int) (tableRef, int, bool) {
	if idx >= len(tokens) {
		return tableRef{}, idx, false
	}
	t := tokens[idx]
	if (t.kind != tokWord && t.kind != tokQuotedIdent) || t.norm == "" {
		return tableRef{}, idx, false
	}
	first := t.norm
	if idx+2 < len(tokens) && isPunct(tokens[idx+1], ".") {
		t2 := tokens[idx+2]
		if (t2.kind == tokWord || t2.kind == tokQuotedIdent) && t2.norm != "" {
			return tableRef{schema: first, name: t2.norm}, idx + 3, true
		}
		return tableRef{}, idx, false
	}
	return tableRef{name: first}, idx + 1, true
}

func isWord(t sqlToken, word string) bool {
	return t.kind == tokWord && t.norm == word
}

func isPunct(t sqlToken, p string) bool {
	return t.kind == tokPunct && t.val == p
}

var tableConstraintKeywords = map[string]bool{
	"constraint": true,
	"primary":    true,
	"unique":     true,
	"check":      true,
	"foreign":    true,
	"exclude":    true,
}

type tableLintState struct {
	ref            tableRef
	origin         string
	hasWorkspace   bool
	hasWorkspaceID bool
	skippedStatic  bool
}

func tableKey(ref tableRef) string {
	schema := ref.schema
	if schema == "" {
		schema = "public"
	}
	return schema + "\x00" + ref.name
}

func applyTableStatements(state map[string]*tableLintState, origin string, tokens []sqlToken) {
	for i := 0; i < len(tokens); i++ {
		switch {
		case isWord(tokens[i], "create"):
			j := i + 1
			if j < len(tokens) && (isWord(tokens[j], "global") || isWord(tokens[j], "local")) {
				j++
			}
			temp := false
			if j < len(tokens) && (isWord(tokens[j], "temp") || isWord(tokens[j], "temporary")) {
				temp = true
				j++
			} else if j < len(tokens) && isWord(tokens[j], "unlogged") {
				j++
			}
			if j >= len(tokens) || !isWord(tokens[j], "table") {
				continue
			}
			j++
			if j+2 < len(tokens) && isWord(tokens[j], "if") && isWord(tokens[j+1], "not") && isWord(tokens[j+2], "exists") {
				j += 3
			}
			ref, next, ok := parseTableRef(tokens, j)
			if !ok {
				continue
			}
			if temp {
				i = next - 1
				continue
			}
			if next >= len(tokens) {
				return
			}
			key := tableKey(ref)
			if (next+1 < len(tokens) && isWord(tokens[next], "partition") && isWord(tokens[next+1], "of")) ||
				isWord(tokens[next], "of") ||
				isWord(tokens[next], "as") {
				state[key] = &tableLintState{ref: ref, origin: origin, skippedStatic: true}
				i = next
				continue
			}
			if !isPunct(tokens[next], "(") {
				i = next - 1
				continue
			}
			end, items := splitTopLevelParen(tokens, next)
			if end+1 < len(tokens) && isWord(tokens[end+1], "inherits") {
				state[key] = &tableLintState{ref: ref, origin: origin, skippedStatic: true}
				i = end
				continue
			}
			st := &tableLintState{ref: ref, origin: origin}
			for _, item := range items {
				if len(item) == 0 {
					continue
				}
				first := item[0]
				if isWord(first, "like") {
					st.skippedStatic = true
					break
				}
				if first.kind == tokWord && tableConstraintKeywords[first.norm] {
					continue
				}
				if first.kind != tokWord && first.kind != tokQuotedIdent {
					continue
				}
				switch first.norm {
				case WorkspaceColumn:
					st.hasWorkspace = true
				case workspaceIDColumn:
					st.hasWorkspaceID = true
				}
			}
			state[key] = st
			i = end

		case isWord(tokens[i], "alter") && i+1 < len(tokens) && isWord(tokens[i+1], "table"):
			j := i + 2
			if j+1 < len(tokens) && isWord(tokens[j], "if") && isWord(tokens[j+1], "exists") {
				j += 2
			}
			if j < len(tokens) && isWord(tokens[j], "only") {
				j++
			}
			ref, next, ok := parseTableRef(tokens, j)
			if !ok {
				continue
			}
			stmtEnd := next
			for stmtEnd < len(tokens) && !isPunct(tokens[stmtEnd], ";") {
				stmtEnd++
			}
			applyAlterTable(state, ref, tokens[next:stmtEnd])
			i = stmtEnd

		case isWord(tokens[i], "drop") && i+1 < len(tokens) && isWord(tokens[i+1], "table"):
			j := i + 2
			if j+1 < len(tokens) && isWord(tokens[j], "if") && isWord(tokens[j+1], "exists") {
				j += 2
			}
			for j < len(tokens) && !isPunct(tokens[j], ";") {
				ref, next, ok := parseTableRef(tokens, j)
				if !ok {
					break
				}
				delete(state, tableKey(ref))
				j = next
				if j < len(tokens) && isPunct(tokens[j], ",") {
					j++
					continue
				}
				break
			}
			i = j
		}
	}
}

func applyAlterTable(state map[string]*tableLintState, ref tableRef, body []sqlToken) {
	key := tableKey(ref)
	actions := splitTopLevelCommas(body)
	for _, act := range actions {
		if len(act) == 0 {
			continue
		}
		switch {
		case isWord(act[0], "add"):
			j := 1
			if j < len(act) && isWord(act[j], "column") {
				j++
			}
			if j+2 < len(act) && isWord(act[j], "if") && isWord(act[j+1], "not") && isWord(act[j+2], "exists") {
				j += 3
			}
			if j < len(act) && (act[j].kind == tokWord || act[j].kind == tokQuotedIdent) && !tableConstraintKeywords[act[j].norm] {
				if st := state[key]; st != nil && act[j].norm == WorkspaceColumn {
					st.hasWorkspace = true
				}
			}

		case isWord(act[0], "drop"):
			j := 1
			if j < len(act) && isWord(act[j], "column") {
				j++
			} else {
				continue
			}
			if j+1 < len(act) && isWord(act[j], "if") && isWord(act[j+1], "exists") {
				j += 2
			}
			if j < len(act) && (act[j].kind == tokWord || act[j].kind == tokQuotedIdent) {
				if st := state[key]; st != nil {
					switch act[j].norm {
					case WorkspaceColumn:
						st.hasWorkspace = false
					case workspaceIDColumn:
						st.hasWorkspaceID = false
					}
				}
			}

		case isWord(act[0], "rename"):
			j := 1
			if j < len(act) && isWord(act[j], "to") {
				if j+1 < len(act) && (act[j+1].kind == tokWord || act[j+1].kind == tokQuotedIdent) && act[j+1].norm != "" {
					if st := state[key]; st != nil {
						delete(state, key)
						st.ref.name = act[j+1].norm
						key = tableKey(st.ref)
						state[key] = st
					}
				}
				continue
			}
			if j < len(act) && isWord(act[j], "column") {
				j++
			}
			if j+2 < len(act) && isWord(act[j+1], "to") &&
				(act[j].kind == tokWord || act[j].kind == tokQuotedIdent) &&
				(act[j+2].kind == tokWord || act[j+2].kind == tokQuotedIdent) {
				if st := state[key]; st != nil {
					oldName, newName := act[j].norm, act[j+2].norm
					switch oldName {
					case WorkspaceColumn:
						st.hasWorkspace = false
					case workspaceIDColumn:
						st.hasWorkspaceID = false
					}
					switch newName {
					case WorkspaceColumn:
						st.hasWorkspace = true
					case workspaceIDColumn:
						st.hasWorkspaceID = true
					}
				}
			}
		}
	}
}

func splitTopLevelCommas(tokens []sqlToken) [][]sqlToken {
	var out [][]sqlToken
	depth := 0
	start := 0
	for i, t := range tokens {
		if isPunct(t, "(") {
			depth++
			continue
		}
		if isPunct(t, ")") {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && isPunct(t, ",") {
			if start < i {
				out = append(out, tokens[start:i])
			}
			start = i + 1
		}
	}
	if start < len(tokens) {
		out = append(out, tokens[start:])
	}
	return out
}

// splitTopLevelParen splits tokens inside the balanced parentheses starting at
// openIdx into top-level comma-separated clauses, returning the index of the
// matching closing parenthesis.
func splitTopLevelParen(tokens []sqlToken, openIdx int) (int, [][]sqlToken) {
	var items [][]sqlToken
	depth := 0
	itemStart := openIdx + 1
	for i := openIdx; i < len(tokens); i++ {
		t := tokens[i]
		if isPunct(t, "(") {
			depth++
			continue
		}
		if isPunct(t, ")") {
			depth--
			if depth == 0 {
				if itemStart < i {
					items = append(items, tokens[itemStart:i])
				}
				return i, items
			}
			continue
		}
		if depth == 1 && isPunct(t, ",") {
			if itemStart < i {
				items = append(items, tokens[itemStart:i])
			}
			itemStart = i + 1
		}
	}
	return len(tokens) - 1, items
}

func parseUnscopedTableName(raw string) (tableRef, error) {
	if strings.Contains(raw, "--") || strings.Contains(raw, "/*") || strings.ContainsAny(raw, "\r\n") {
		return tableRef{}, fmt.Errorf("invalid unscoped table name %q: comments and newlines are not allowed", raw)
	}
	ref, err := parseTableRefArg(raw)
	if err != nil {
		return tableRef{}, fmt.Errorf("invalid unscoped table name %q: %w", raw, err)
	}
	return ref, nil
}

func collectUnscoped(migrations []migration, extra []string) (unscopedSet, error) {
	set := newUnscopedSet()
	for _, m := range migrations {
		for _, ref := range m.unscoped {
			set.add(ref)
		}
	}
	for _, raw := range extra {
		ref, err := parseUnscopedTableName(raw)
		if err != nil {
			return set, err
		}
		set.add(ref)
	}
	return set, nil
}

func lintMigrations(migrations []migration, extraUnscoped []string) error {
	unscoped, err := collectUnscoped(migrations, extraUnscoped)
	if err != nil {
		return err
	}
	state := map[string]*tableLintState{}
	for _, m := range migrations {
		parsed, err := scanMigrationSQL(m.name+".sql", m.sql)
		if err != nil {
			return err
		}
		applyTableStatements(state, m.name, parsed.tokens)
	}
	keys := make([]string, 0, len(state))
	for k := range state {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		tbl := state[k]
		if tbl.skippedStatic || tbl.hasWorkspace || unscoped.matches(tbl.ref) {
			continue
		}
		if tbl.hasWorkspaceID {
			return fmt.Errorf("migration %s: table %q uses column %q instead of %q; rename %q to %q so row-level security scopes it, or opt out with %q",
				tbl.origin, tbl.ref.String(), workspaceIDColumn, WorkspaceColumn, workspaceIDColumn, WorkspaceColumn, "-- railgrid:unscoped "+tbl.ref.String())
		}
		return fmt.Errorf("migration %s: table %q is missing a %q column required for row-level security; add %q, or opt out with %q",
			tbl.origin, tbl.ref.String(), WorkspaceColumn, WorkspaceColumn+" text NOT NULL", "-- railgrid:unscoped "+tbl.ref.String())
	}
	return nil
}

// migrate brings the database's current schema to migrations, in one
// transaction under an advisory lock of the schema: replicas starting
// together, and a development sandbox restarting on every change, apply each
// migration once, and a migration that fails leaves nothing behind. Then
// every table with a workspace column is scoped to the workspace of the
// statements made on it (scope).
//
// A migration applied before is checked against its checksum and never run
// again: changing it fails here, by name. A migration the database has and
// the binary has not is a database ahead of the binary (an older image,
// rolled back): that is said, and the binary serves on.
//
// A disposable database (a development sandbox's, EnvDisposable) is not held
// to its history: when an applied migration was edited, or the binary no
// longer has one, the schema is dropped and every migration applied again,
// in the same transaction, and the log says which migration made it so.
func migrate(ctx context.Context, conn *sql.DB, migrations []migration, disposable bool, unscopedTables []string) error {
	unscoped, err := collectUnscoped(migrations, unscopedTables)
	if err != nil {
		return err
	}
	log := klog.FromContext(ctx).WithName("database")
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("reaching the database: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('`+migrationsTable+`.' || current_schema()))`); err != nil {
		return fmt.Errorf("waiting for the migrations lock: %w", err)
	}
	applied, err := appliedMigrations(ctx, tx)
	if err != nil {
		return err
	}
	if diverged := divergence(migrations, applied, disposable); diverged != nil {
		if !disposable {
			return diverged
		}
		log.Info("The development database's migrations diverged from the add-on's: dropping its schema and migrating it again from the first; its rows are gone", "reason", diverged.Error())
		if err := reset(ctx, tx); err != nil {
			return err
		}
		applied = map[int64]migration{}
	}

	var pending []migration
	known := map[int64]bool{}
	for _, m := range migrations {
		known[m.version] = true
		if _, ok := applied[m.version]; !ok {
			pending = append(pending, m)
		}
	}
	for version, m := range applied {
		if !known[version] {
			log.Info("The database has a migration this binary does not: it was migrated by a newer one", "migration", m.name, "version", version)
		}
	}

	if len(pending) > 0 {
		// A migration sees every workspace's rows: one that moves data must.
		// The tables are scoped again below, before anything commits, so no
		// other statement sees them unscoped.
		if err := unscope(ctx, tx); err != nil {
			return err
		}
	}
	for _, m := range pending {
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+migrationsTable+` (version, name, checksum) VALUES ($1, $2, $3)`, m.version, m.name, m.checksum); err != nil {
			return err
		}
		log.Info("Applied a migration", "migration", m.name)
	}
	if err := scope(ctx, tx, unscoped); err != nil {
		return err
	}
	return tx.Commit()
}

// appliedMigrations creates the migrations table when the schema has none,
// and returns what it records.
func appliedMigrations(ctx context.Context, tx *sql.Tx) (map[int64]migration, error) {
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+migrationsTable+` (
		version bigint PRIMARY KEY,
		name text NOT NULL,
		checksum text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return nil, fmt.Errorf("creating %s: %w", migrationsTable, err)
	}
	applied := map[int64]migration{}
	rows, err := tx.QueryContext(ctx, `SELECT version, name, checksum FROM `+migrationsTable)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var m migration
		if err := rows.Scan(&m.version, &m.name, &m.checksum); err != nil {
			_ = rows.Close()
			return nil, err
		}
		applied[m.version] = m
	}
	return applied, rows.Close()
}

// divergence is why applied is not a history of migrations, or nil: an
// applied migration was edited since. To a disposable database an applied
// migration the binary no longer has (renamed, renumbered or deleted) is one
// too; an ordinary database takes that for a newer binary's (migrate).
func divergence(migrations []migration, applied map[int64]migration, disposable bool) error {
	known := map[int64]bool{}
	for _, m := range migrations {
		known[m.version] = true
		if was, ok := applied[m.version]; ok && was.checksum != m.checksum {
			return fmt.Errorf("migration %s was changed after it was applied: an applied migration is never edited; undo the change and add a new migration that makes it", m.name)
		}
	}
	if !disposable {
		return nil
	}
	var removed []int64
	for version := range applied {
		if !known[version] {
			removed = append(removed, version)
		}
	}
	if len(removed) == 0 {
		return nil
	}
	slices.Sort(removed)
	return fmt.Errorf("migration %s was applied and the add-on no longer has it", applied[removed[0]].name)
}

// reset drops the current schema with everything in it and creates it again,
// owned by the add-on's role, with an empty migrations table. The add-on's
// role may: it owns its database, and so the schema public, which belongs to
// the database's owner.
func reset(ctx context.Context, tx *sql.Tx) error {
	var schema string
	if err := tx.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		return fmt.Errorf("finding the schema to drop: %w", err)
	}
	name := pq.QuoteIdentifier(schema)
	if _, err := tx.ExecContext(ctx, `DROP SCHEMA `+name+` CASCADE`); err != nil {
		return fmt.Errorf("dropping the development database's schema %s: %w", schema, err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE SCHEMA `+name); err != nil {
		return fmt.Errorf("creating the development database's schema %s again: %w", schema, err)
	}
	_, err := appliedMigrations(ctx, tx)
	return err
}

// scopedTables are the tables of the current schema with a workspace column.
func scopedTables(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.relname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p')
		  AND a.attname = $1 AND NOT a.attisdropped
		ORDER BY c.relname`, WorkspaceColumn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, err
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}

// scope verifies every user table in the current schema (other than
// migrationsTable and explicitly opted-out tables) has a workspace column, and
// gives every table with a workspace column row-level security that shows a
// statement the rows of its workspace only, forced on the table's owner,
// which the add-on connects as. Only what is missing is changed: a start with
// nothing to migrate takes no table lock.
func scope(ctx context.Context, tx *sql.Tx, unscoped unscopedSet) error {
	rows, err := tx.QueryContext(ctx, `SELECT n.nspname, c.relname, c.relrowsecurity, c.relforcerowsecurity,
			EXISTS (SELECT 1 FROM pg_policy p WHERE p.polrelid = c.oid AND p.polname = $2),
			EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = $1 AND NOT a.attisdropped),
			EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = $3 AND NOT a.attisdropped)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p') AND c.relpersistence <> 't'
		ORDER BY c.relname`, WorkspaceColumn, policyName, workspaceIDColumn)
	if err != nil {
		return err
	}
	type table struct {
		schema, name          string
		enabled, forced, have bool
		hasWorkspace          bool
		hasWorkspaceID        bool
	}
	var tables []table
	for rows.Next() {
		var t table
		if err := rows.Scan(&t.schema, &t.name, &t.enabled, &t.forced, &t.have, &t.hasWorkspace, &t.hasWorkspaceID); err != nil {
			_ = rows.Close()
			return err
		}
		tables = append(tables, t)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, t := range tables {
		if t.name == migrationsTable {
			continue
		}
		if !t.hasWorkspace {
			if unscoped.matches(tableRef{schema: t.schema, name: t.name}) {
				continue
			}
			if t.hasWorkspaceID {
				return fmt.Errorf("table %q uses column %q instead of %q; rename %q to %q so row-level security scopes it, or opt out with %q or database.WithUnscopedTables(%q)",
					t.name, workspaceIDColumn, WorkspaceColumn, workspaceIDColumn, WorkspaceColumn, "-- railgrid:unscoped "+t.name, t.name)
			}
			return fmt.Errorf("table %q is missing a %q column required for row-level security; add %q, or opt out with %q or database.WithUnscopedTables(%q)",
				t.name, WorkspaceColumn, WorkspaceColumn+" text NOT NULL", "-- railgrid:unscoped "+t.name, t.name)
		}
		name := pq.QuoteIdentifier(t.name)
		var statements []string
		if !t.enabled {
			statements = append(statements, `ALTER TABLE `+name+` ENABLE ROW LEVEL SECURITY`)
		}
		if !t.forced {
			statements = append(statements, `ALTER TABLE `+name+` FORCE ROW LEVEL SECURITY`)
		}
		if !t.have {
			predicate := WorkspaceColumn + ` = current_setting('` + workspaceSetting + `', true)`
			statements = append(statements, `CREATE POLICY `+policyName+` ON `+name+` USING (`+predicate+`) WITH CHECK (`+predicate+`)`)
		}
		for _, statement := range statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("scoping %s to its workspaces: %w", t.name, err)
			}
		}
	}
	return nil
}

// unscope lifts the policy off the table's owner for the rest of the
// transaction; scope puts it back.
func unscope(ctx context.Context, tx *sql.Tx) error {
	tables, err := scopedTables(ctx, tx)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+pq.QuoteIdentifier(table)+` NO FORCE ROW LEVEL SECURITY`); err != nil {
			return fmt.Errorf("migrating %s: %w", table, err)
		}
	}
	return nil
}
