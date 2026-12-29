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

package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type tarEntry struct {
	name string
	data string
	mode byte
}

// githubTarball mimics codeload.github.com: a pax global header carrying
// the commit, then every file under one top-level directory.
func githubTarball(t *testing.T, commit string, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if commit != "" {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": commit}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = tar.TypeReg
		}
		hdr := &tar.Header{Typeflag: mode, Name: e.name, Mode: 0o644, Size: int64(len(e.data))}
		if mode == tar.TypeDir {
			hdr.Mode = 0o755
		}
		if mode == tar.TypeSymlink {
			hdr.Linkname = e.data
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if mode == tar.TypeReg {
			if _, err := tw.Write([]byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const railgridSkillDoc = "---\nname: railgrid\ndescription: Use when driving a railgrid hub as a user.\n---\n\n# railgrid\n"

func sampleEntries() []tarEntry {
	return []tarEntry{
		{name: "railgrid-main/", mode: tar.TypeDir},
		{name: "railgrid-main/README.md", data: "top-level readme, not a skill"},
		{name: "railgrid-main/skills/README.md", data: "about the skills dir, not a skill"},
		{name: "railgrid-main/skills/railgrid/", mode: tar.TypeDir},
		{name: "railgrid-main/skills/railgrid/SKILL.md", data: railgridSkillDoc},
		{name: "railgrid-main/skills/railgrid/references/", mode: tar.TypeDir},
		{name: "railgrid-main/skills/railgrid/references/cli.md", data: "# cli\n"},
		{name: "railgrid-main/skills/railgrid/.claude-plugin/plugin.json", data: `{"name":"railgrid"}`},
		{name: "railgrid-main/skills/not-a-skill/notes.md", data: "no SKILL.md here"},
		{name: "railgrid-main/skills/sample/SKILL.md", data: "---\nname: sample\ndescription: \"Quoted description\"\n---\n"},
		{name: "railgrid-main/pkg/cli/skills.go", data: "package cli"},
	}
}

// serveTarball points skillsArchiveURL at a test server for the test's
// lifetime and records the last requested path.
func serveTarball(t *testing.T, status int, body []byte) *string {
	t.Helper()
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if ua := r.Header.Get("User-Agent"); !strings.HasPrefix(ua, "railgrid-cli/") {
			t.Errorf("User-Agent = %q, want railgrid-cli/…", ua)
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	prev := skillsArchiveURL
	skillsArchiveURL = func(repo, ref string) string { return srv.URL + "/" + repo + "/tar.gz/" + ref }
	t.Cleanup(func() { skillsArchiveURL = prev })
	return &gotPath
}

func runSkills(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := NewRoot(Options{})
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"skills"}, args...))
	err := root.Execute()
	return out.String(), err
}

func TestReadSkillsArchive(t *testing.T) {
	a, err := readSkillsArchive(bytes.NewReader(githubTarball(t, "0123456789abcdef0123456789abcdef01234567", sampleEntries())))
	if err != nil {
		t.Fatal(err)
	}
	if a.Commit != "0123456789abcdef0123456789abcdef01234567" {
		t.Errorf("commit = %q", a.Commit)
	}
	if got := a.names(); strings.Join(got, ",") != "railgrid,sample" {
		t.Errorf("skills = %v, want railgrid and sample only (README.md and dirs without SKILL.md are not skills)", got)
	}
	f := a.Skills["railgrid"]
	if f.Description != "Use when driving a railgrid hub as a user." {
		t.Errorf("description = %q", f.Description)
	}
	var paths []string
	for _, file := range f.Files {
		paths = append(paths, file.Path)
	}
	if want := ".claude-plugin/plugin.json,SKILL.md,references/cli.md"; strings.Join(paths, ",") != want {
		t.Errorf("files = %v, want %s", paths, want)
	}
	if a.Skills["sample"].Description != "Quoted description" {
		t.Errorf("quoted description not unwrapped: %q", a.Skills["sample"].Description)
	}
}

func TestReadSkillsArchiveRejectsUnsafePaths(t *testing.T) {
	for _, name := range []string{
		"railgrid-main/skills/railgrid/../../etc/passwd",
		"railgrid-main/skills/railgrid/refs/../../x",
		"railgrid-main/skills/../x/SKILL.md",
		"railgrid-main/skills/Bad Name/SKILL.md",
		"railgrid-main/skills/railgrid//double",
	} {
		_, err := readSkillsArchive(bytes.NewReader(githubTarball(t, "", []tarEntry{{name: name, data: "x"}})))
		if err == nil || !strings.Contains(err.Error(), "unsafe path") {
			t.Errorf("%q: err = %v, want unsafe path", name, err)
		}
	}
	// Symlinks and other non-regular entries are skipped, never followed.
	a, err := readSkillsArchive(bytes.NewReader(githubTarball(t, "", []tarEntry{
		{name: "railgrid-main/skills/railgrid/SKILL.md", data: railgridSkillDoc},
		{name: "railgrid-main/skills/railgrid/evil", data: "/etc/passwd", mode: tar.TypeSymlink},
	})))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(a.Skills["railgrid"].Files); n != 1 {
		t.Errorf("symlink was kept: %d files", n)
	}
}

func TestReadSkillsArchiveLimits(t *testing.T) {
	big := strings.Repeat("x", skillsMaxFileBytes+1)
	_, err := readSkillsArchive(bytes.NewReader(githubTarball(t, "", []tarEntry{{name: "railgrid-main/skills/railgrid/SKILL.md", data: big}})))
	if err == nil || !strings.Contains(err.Error(), "per-file limit") {
		t.Errorf("err = %v, want per-file limit", err)
	}
}

func TestSkillsListAndInstall(t *testing.T) {
	gotPath := serveTarball(t, http.StatusOK, githubTarball(t, "abcdef0123456789", sampleEntries()))
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	out, err := runSkills(t, "list", "--ref", "v9")
	if err != nil {
		t.Fatalf("list: %v\n%s", err, out)
	}
	want := "NAME       FILES   DESCRIPTION\n" +
		"railgrid   3       Use when driving a railgrid hub as a user.\n" +
		"sample     1       Quoted description\n"
	if out != want {
		t.Errorf("list = %q, want %q", out, want)
	}
	if *gotPath != "/railgrid/railgrid/tar.gz/v9" {
		t.Errorf("fetched %q, want the v9 archive of the default repo", *gotPath)
	}

	out, err = runSkills(t, "install", "railgrid")
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	for _, dir := range []string{
		filepath.Join(home, ".claude", "skills", "railgrid"),
		filepath.Join(home, ".agents", "skills", "railgrid"),
	} {
		doc, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
		if err != nil {
			t.Fatalf("%s: %v\n%s", dir, err, out)
		}
		if string(doc) != railgridSkillDoc {
			t.Errorf("%s: SKILL.md content differs", dir)
		}
		if _, err := os.Stat(filepath.Join(dir, "references", "cli.md")); err != nil {
			t.Errorf("%s: nested file missing: %v", dir, err)
		}
		mb, err := os.ReadFile(filepath.Join(dir, skillsMarkerFile))
		if err != nil {
			t.Fatalf("%s: marker: %v", dir, err)
		}
		var m skillsMarker
		if err := json.Unmarshal(mb, &m); err != nil {
			t.Fatal(err)
		}
		if m.Repo != "railgrid/railgrid" || m.Ref != "main" || m.Commit != "abcdef0123456789" || m.Skill != "railgrid" || len(m.Files) != 3 {
			t.Errorf("%s: marker = %+v", dir, m)
		}
		if !strings.Contains(out, dir) {
			t.Errorf("output does not mention %s:\n%s", dir, out)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "sample")); !os.IsNotExist(err) {
		t.Errorf("sample was installed although only railgrid was named")
	}
	if !strings.Contains(out, "railgrid/railgrid@main (abcdef012345)") {
		t.Errorf("output lacks the source line:\n%s", out)
	}

	// Re-running replaces what railgrid installed, dropping files that are gone.
	stale := filepath.Join(home, ".claude", "skills", "railgrid", "references", "old.md")
	if err := os.WriteFile(stale, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runSkills(t, "install", "--target", "claude"); err != nil {
		t.Fatalf("reinstall: %v\n%s", err, out)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale file survived reinstall")
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "sample", "SKILL.md")); err != nil {
		t.Errorf("install with no names should install every skill: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "sample")); !os.IsNotExist(err) {
		t.Errorf("--target claude touched the codex directory")
	}
}

func TestSkillsInstallRefusesForeignDirectory(t *testing.T) {
	serveTarball(t, http.StatusOK, githubTarball(t, "", sampleEntries()))
	dir := t.TempDir()
	mine := filepath.Join(dir, "railgrid")
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mine, "SKILL.md"), []byte("hand-written"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runSkills(t, "install", "railgrid", "--dir", dir)
	if err == nil || !strings.Contains(err.Error(), "was not installed by 'railgrid skills'; pass --force") {
		t.Fatalf("err = %v, want refusal\n%s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(mine, "SKILL.md")); string(b) != "hand-written" {
		t.Errorf("hand-written skill was modified")
	}

	if out, err := runSkills(t, "install", "railgrid", "--dir", dir, "--force"); err != nil {
		t.Fatalf("--force: %v\n%s", err, out)
	} else if !strings.Contains(out, mine+" (3 files)") {
		t.Errorf("output does not mention %s:\n%s", mine, out)
	}
	if b, _ := os.ReadFile(filepath.Join(mine, "SKILL.md")); string(b) != railgridSkillDoc {
		t.Errorf("--force did not replace the skill")
	}

	// A symlink (like the repo's own .agents/skills/railgrid) is never replaced.
	link := filepath.Join(t.TempDir(), "railgrid")
	if err := os.Symlink(mine, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if _, err := runSkills(t, "install", "railgrid", "--dir", filepath.Dir(link), "--force"); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Errorf("err = %v, want symlink refusal", err)
	}
}

func TestSkillsInstallErrors(t *testing.T) {
	serveTarball(t, http.StatusNotFound, nil)
	if _, err := runSkills(t, "install", "--ref", "nope", "--dir", t.TempDir()); err == nil || !strings.Contains(err.Error(), `no branch, tag or commit "nope"`) {
		t.Errorf("404: err = %v", err)
	}

	serveTarball(t, http.StatusOK, githubTarball(t, "", sampleEntries()))
	if _, err := runSkills(t, "install", "missing", "--dir", t.TempDir()); err == nil || !strings.Contains(err.Error(), `no skill "missing" in railgrid/railgrid@main`) || !strings.Contains(err.Error(), "have: railgrid, sample") {
		t.Errorf("unknown skill: err = %v", err)
	}
	if _, err := runSkills(t, "install", "--target", "vim", "--dir", ""); err == nil || !strings.Contains(err.Error(), `unsupported --target "vim"`) {
		t.Errorf("bad target: err = %v", err)
	}
	if _, err := runSkills(t, "install", "--scope", "global"); err == nil || !strings.Contains(err.Error(), `unsupported --scope "global"`) {
		t.Errorf("bad scope: err = %v", err)
	}

	serveTarball(t, http.StatusOK, githubTarball(t, "", []tarEntry{{name: "railgrid-main/README.md", data: "x"}}))
	if _, err := runSkills(t, "list"); err == nil || !strings.Contains(err.Error(), "has no skills") {
		t.Errorf("empty archive: err = %v", err)
	}
}

func TestSkillsTargetsProjectScope(t *testing.T) {
	wd := t.TempDir()
	t.Chdir(wd)
	targets, err := skillsTargets(skillsTargetAll, skillsScopeProject, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 || targets[0].dir != filepath.Join(wd, ".claude", "skills") || targets[1].dir != filepath.Join(wd, ".agents", "skills") {
		t.Errorf("targets = %+v", targets)
	}
}

// TestSkillsInstallFromDirectory installs from a local directory, with no
// GitHub in sight.
func TestSkillsInstallFromDirectory(t *testing.T) {
	src := t.TempDir()
	for name, data := range map[string]string{
		"railgrid/SKILL.md":          railgridSkillDoc,
		"railgrid/references/cli.md": "# cli\n",
		"not-a-skill/notes.md":       "no SKILL.md here",
		"README.md":                  "about the directory",
	} {
		file := filepath.Join(src, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "railgrid", "evil")); err != nil {
		t.Log("symlinks unavailable:", err)
	}

	out, err := runSkills(t, "list", "--from", src)
	if err != nil {
		t.Fatalf("list: %v\n%s", err, out)
	}
	if !strings.Contains(out, "railgrid   2 ") || strings.Contains(out, "not-a-skill") {
		t.Errorf("list = %q, want the railgrid skill with its 2 files and nothing else", out)
	}

	dir := t.TempDir()
	if out, err = runSkills(t, "install", "--from", src, "--dir", dir); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Installed from "+src) {
		t.Errorf("output does not name the source directory:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "railgrid", "references", "cli.md")); err != nil {
		t.Errorf("nested file missing: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "railgrid", "evil")); !os.IsNotExist(err) {
		t.Errorf("a symlink was installed")
	}

	if _, err := runSkills(t, "install", "--from", src, "--ref", "v1", "--dir", dir); err == nil {
		t.Errorf("--from with --ref was accepted")
	}
	if _, err := runSkills(t, "list", "--from", t.TempDir()); err == nil || !strings.Contains(err.Error(), "has no skills") {
		t.Errorf("empty directory: err = %v", err)
	}
}

// TestShippedSkills installs this repository's own skills/, so a skill that
// install or a client would refuse fails here and not on somebody's computer.
func TestShippedSkills(t *testing.T) {
	dir := t.TempDir()
	if out, err := runSkills(t, "install", "--from", filepath.Join("..", "..", skillsSourceDir), "--dir", dir); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "railgrid", "SKILL.md")); err != nil {
		t.Fatalf("the railgrid skill is not shipped: %v", err)
	}

	installed, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	link := regexp.MustCompile(`\]\((references/[^)#]+)`)
	for _, skill := range installed {
		doc, err := os.ReadFile(filepath.Join(dir, skill.Name(), "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		meta := skillFrontmatter(doc)
		if meta["name"] != skill.Name() {
			t.Errorf("%s: its SKILL.md is named %q", skill.Name(), meta["name"])
		}
		// The longest description a client is sure to take.
		if n := len(meta["description"]); n == 0 || n > 1024 {
			t.Errorf("%s: its description is %d bytes, want 1 to 1024", skill.Name(), n)
		}
		for _, match := range link.FindAllStringSubmatch(string(doc), -1) {
			if _, err := os.Stat(filepath.Join(dir, skill.Name(), filepath.FromSlash(match[1]))); err != nil {
				t.Errorf("%s: SKILL.md links to a file that is not there: %s", skill.Name(), match[1])
			}
		}
	}
}
