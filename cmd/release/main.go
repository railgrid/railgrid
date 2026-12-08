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

// Command release cuts release tags for railgrid.
//
// The platform is one release: the hub, the operator, Dex, every core add-on
// and the infrastructure add-on's companion images (the access gate, the dev
// agent, the universal dev image) are published under one version, which is
// the version a Platform names. The two Node SDKs generated apps install are
// npm packages with a version line of their own:
//
//	platform      v<X.Y.Z>                release.yaml publishes every image and
//	                                      the operator's chart at this version;
//	                                      publish-addon-scaffold.yaml the scaffold
//	auth-node     auth-node/v<X.Y.Z>      auth-node-release.yaml publishes
//	                                      @railgrid/auth-node
//	actions-node  actions-node/v<X.Y.Z>   actions-node-release.yaml publishes
//	                                      @railgrid/actions-node
//
// For the platform it finds the latest existing tag, bumps it (patch by
// default), and creates and pushes the new tag. An SDK is tagged with the
// version its package.json declares at the tagged commit, which must be ahead
// of its latest tag: bump package.json, merge, then release. The release
// workflows do the rest.
//
// Usage:
//
//	release <component...|all> [flags]
//
//	release current               # print every component's latest tag
//	release platform              # bump v* patch and push
//	release platform --minor      # bump v* minor
//	release actions-node          # tag the version its package.json declares
//	release platform --tag v0.4.0 # explicit version
//	release all --dry-run         # preview every component's next tag
//
// Flags:
//
//	--tag <vX.Y.Z>   set the exact version; every targeted component gets it
//	                 (must be ahead of each targeted component's latest tag)
//	--minor          bump the minor (default: patch)
//	--major          bump the major
//	--ref <commit>   commit/ref to tag (default: HEAD)
//	--dry-run        print the plan, create nothing
//	-y, --yes        don't prompt for confirmation before pushing
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// component describes a release line: its tag prefix (the version is appended
// directly, e.g. prefix "v" + "0.0.73" = "v0.0.73") and a one-line summary of
// what cutting the tag sets in motion — shown in the plan so a dry-run makes the
// downstream effect obvious. Order in componentOrder matters for `all`.
//
// A component with a packageJSON is an npm package: its version is the one
// that file declares at the tagged commit, never a bump of the latest tag,
// because the workflow publishes what package.json says.
type component struct {
	prefix      string
	triggers    string
	packageJSON string
}

var componentOrder = []string{"platform", "auth-node", "actions-node"}

var components = map[string]component{
	"platform":     {prefix: "v", triggers: "release.yaml publishes every image (ghcr.io/railgrid/railgrid-*) and the operator's chart at this version; publish-addon-scaffold.yaml the add-on scaffold"},
	"auth-node":    {prefix: "auth-node/v", triggers: "auth-node-release.yaml publishes @railgrid/auth-node to npm", packageJSON: "pkg/addons/apps/sdk/auth-node/package.json"},
	"actions-node": {prefix: "actions-node/v", triggers: "actions-node-release.yaml publishes @railgrid/actions-node to npm", packageJSON: "pkg/addons/apps/sdk/actions-node/package.json"},
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

type options struct {
	tag    string // explicit version override (e.g. "v0.0.1")
	bump   string // "patch" | "minor" | "major"
	ref    string // commit/ref to tag
	dryRun bool
	yes    bool
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		usage()
		return nil
	}
	// Leading positional args are the targets: one or more component names, or
	// a single pseudo-target (`all` / `current`). Flags follow them.
	var targets []string
	i := 0
	for ; i < len(args) && !strings.HasPrefix(args[i], "-"); i++ {
		targets = append(targets, args[i])
	}
	if slices.Contains(targets, "current") {
		if len(targets) > 1 {
			return fmt.Errorf("`current` prints every component's latest tag — don't list components alongside it")
		}
		return printCurrent()
	}
	opts := options{bump: "patch", ref: "HEAD"}

	for ; i < len(args); i++ {
		switch args[i] {
		case "--tag":
			i++
			if i >= len(args) {
				return fmt.Errorf("--tag needs a value")
			}
			opts.tag = args[i]
		case "--minor":
			opts.bump = "minor"
		case "--major":
			opts.bump = "major"
		case "--ref":
			i++
			if i >= len(args) {
				return fmt.Errorf("--ref needs a value")
			}
			opts.ref = args[i]
		case "--dry-run":
			opts.dryRun = true
		case "-y", "--yes":
			opts.yes = true
		default:
			return fmt.Errorf("unknown flag %q (try --help)", args[i])
		}
	}

	// Resolve the target component set.
	var names []string
	if slices.Contains(targets, "all") {
		if len(targets) > 1 {
			return fmt.Errorf("`all` already covers every component — don't list components alongside it")
		}
		// Without --tag each line bumps from its own latest.
		names = componentOrder
	} else {
		selected := map[string]bool{}
		for _, t := range targets {
			if _, ok := components[t]; !ok {
				return fmt.Errorf("unknown component %q; valid: all, %s", t, strings.Join(componentOrder, ", "))
			}
			selected[t] = true
		}
		// Walk componentOrder rather than the command line: duplicates collapse.
		for _, name := range componentOrder {
			if selected[name] {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return fmt.Errorf("no component given (try --help)")
	}

	commit, err := gitOut("rev-parse", "--short", opts.ref)
	if err != nil {
		return fmt.Errorf("resolving ref %q: %w", opts.ref, err)
	}
	branch, _ := gitOut("rev-parse", "--abbrev-ref", "HEAD")

	var explicit version
	if opts.tag != "" {
		v, ok := parseVersion(opts.tag)
		if !ok {
			return fmt.Errorf("invalid --tag %q (want vMAJOR.MINOR.PATCH[-pre])", opts.tag)
		}
		explicit = v
	}

	// Tags that already exist. Tagging is all-or-nothing: every component is
	// vetted against both sets before anything is created, so a collision on
	// the last component of `all` can't surface after the others are
	// pushed. The remote lookup is best effort — offline, localTags still
	// catches the common case.
	localTags, err := existingTags()
	if err != nil {
		return err
	}
	remoteTags := existingRemoteTags()

	// Build the plan, collecting every component's problems rather than
	// failing on the first — with `all` you want the full list in one go.
	type plan struct{ name, from, fullTag, triggers string }
	var plans []plan
	var problems []string
	for _, name := range names {
		comp := components[name]
		latest, hasLatest, err := latestTag(comp.prefix)
		if err != nil {
			return err
		}

		from := "(none)"
		if hasLatest {
			from = comp.prefix + strings.TrimPrefix(latest.String(), "v")
		}

		var next version
		switch {
		case comp.packageJSON != "":
			declared, err := packageVersion(opts.ref, comp.packageJSON)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%-15s %v", name, err))
				continue
			}
			if opts.tag != "" && declared != explicit {
				problems = append(problems, fmt.Sprintf("%-15s %s declares %s, not %s", name, comp.packageJSON, declared, opts.tag))
				continue
			}
			if hasLatest && !less(latest, declared) {
				problems = append(problems, fmt.Sprintf("%-15s already at %s: bump the version in %s first", name, from, comp.packageJSON))
				continue
			}
			next = declared
		case opts.tag != "":
			// An explicit version must move every targeted line forward.
			if hasLatest && !less(latest, explicit) {
				problems = append(problems, fmt.Sprintf("%-15s already at %s — %s is not ahead of it", name, from, opts.tag))
				continue
			}
			next = explicit
		case hasLatest:
			next = bump(latest, opts.bump)
		default:
			next = version{0, 0, 1, ""} // first release
		}

		full := comp.prefix + strings.TrimPrefix(next.String(), "v")
		switch {
		case localTags[full]:
			problems = append(problems, fmt.Sprintf("%-15s %s already exists locally", name, full))
			continue
		case remoteTags[full]:
			problems = append(problems, fmt.Sprintf("%-15s %s already exists on origin", name, full))
			continue
		}
		plans = append(plans, plan{name, from, full, comp.triggers})
	}
	if len(problems) > 0 {
		return fmt.Errorf("%d of %d component(s) cannot be tagged — nothing was created:\n  %s",
			len(problems), len(names), strings.Join(problems, "\n  "))
	}

	// Show the plan: the version step and what each tag sets in motion.
	fmt.Printf("Tagging commit %s (%s):\n\n", commit, branch)
	for _, p := range plans {
		fmt.Printf("  %-15s %s  ->  %s\n", p.name, p.from, p.fullTag)
		fmt.Printf("  %-15s   ↳ %s\n", "", p.triggers)
	}
	fmt.Println()

	if opts.dryRun {
		fmt.Println("dry-run — would run:")
		for _, p := range plans {
			fmt.Printf("  git tag %s %s && git push origin %s\n", p.fullTag, opts.ref, p.fullTag)
		}
		return nil
	}

	if !opts.yes {
		ok, err := confirm(fmt.Sprintf("Create and push %d tag(s)? [y/N] ", len(plans)))
		if err != nil {
			return err
		}
		if !ok {
			fmt.Println("aborted.")
			return nil
		}
	}

	// Create the tags locally first; only push once all are created so a bad
	// version doesn't leave a half-pushed set.
	for _, p := range plans {
		if err := gitRun("tag", p.fullTag, opts.ref); err != nil {
			return fmt.Errorf("creating tag %s: %w", p.fullTag, err)
		}
	}
	for _, p := range plans {
		if err := gitRun("push", "origin", p.fullTag); err != nil {
			return fmt.Errorf("pushing tag %s: %w (other tags were created locally; `git push origin <tag>` to retry)", p.fullTag, err)
		}
		fmt.Printf("pushed %s\n", p.fullTag)
	}
	fmt.Println("\nDone — the release workflows will pick these up.")
	return nil
}

// printCurrent prints the latest existing tag for every component, in
// componentOrder, so you can see each release line's current version at a
// glance without cutting anything.
func printCurrent() error {
	fmt.Println("Current latest versions:")
	fmt.Println()
	for _, name := range componentOrder {
		comp := components[name]
		latest, hasLatest, err := latestTag(comp.prefix)
		if err != nil {
			return err
		}
		current := "(none)"
		if hasLatest {
			current = comp.prefix + strings.TrimPrefix(latest.String(), "v")
		}
		fmt.Printf("  %-15s %s\n", name, current)
	}
	return nil
}

// packageVersion returns the version the package.json at path declares in the
// commit ref.
func packageVersion(ref, path string) (version, error) {
	out, err := gitOut("show", ref+":"+path)
	if err != nil {
		return version{}, fmt.Errorf("reading %s at %s: %w", path, ref, err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(out), &pkg); err != nil {
		return version{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	v, ok := parseVersion(pkg.Version)
	if !ok {
		return version{}, fmt.Errorf("%s declares version %q, not MAJOR.MINOR.PATCH[-pre]", path, pkg.Version)
	}
	return v, nil
}

// existingTags returns every tag in the local repository, as a set.
func existingTags() (map[string]bool, error) {
	out, err := gitOut("tag", "-l")
	if err != nil {
		return nil, fmt.Errorf("listing tags: %w", err)
	}
	return tagSet(out, ""), nil
}

// existingRemoteTags returns the tags on origin, as a set. A tag that exists
// only on the remote would fail at push time — after earlier tags in the same
// run were already pushed — so it's worth one network round-trip to catch.
// Returns nil when origin is unreachable: an offline dry-run is more useful
// than a hard failure, and `git push` still refuses the tag either way.
func existingRemoteTags() map[string]bool {
	out, err := gitOut("ls-remote", "--tags", "origin")
	if err != nil {
		return nil
	}
	return tagSet(out, "refs/tags/")
}

// tagSet parses tag names out of git output, one per line. Lines may carry a
// leading "<sha>\t" (ls-remote) and refs may be suffixed "^{}" (the annotated
// tag's dereferenced commit); both are stripped. Only names carrying trim as a
// prefix are kept, with that prefix removed.
func tagSet(out, trim string) map[string]bool {
	set := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		name := strings.TrimSpace(line)
		if _, after, found := strings.Cut(name, "\t"); found {
			name = after
		}
		name = strings.TrimSuffix(name, "^{}")
		if name == "" || !strings.HasPrefix(name, trim) {
			continue
		}
		set[strings.TrimPrefix(name, trim)] = true
	}
	return set
}

// latestTag returns the highest semver tag carrying prefix, with the prefix
// stripped. hasLatest is false when no matching tag exists.
func latestTag(prefix string) (version, bool, error) {
	out, err := gitOut("tag", "-l", prefix+"*")
	if err != nil {
		return version{}, false, fmt.Errorf("listing tags %q: %w", prefix+"*", err)
	}
	var vs []version
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, prefix) {
			continue
		}
		// The bare "v" prefix matches any tag starting with v (a branch-like
		// "v2.finalizers", say): parseVersion keeps versions only.
		if v, ok := parseVersion("v" + strings.TrimPrefix(line, prefix)); ok {
			vs = append(vs, v)
		}
	}
	if len(vs) == 0 {
		return version{}, false, nil
	}
	sort.Slice(vs, func(i, j int) bool { return less(vs[i], vs[j]) })
	return vs[len(vs)-1], true, nil
}

// version is a parsed semver (vMAJOR.MINOR.PATCH[-prerelease]).
type version struct {
	major, minor, patch int
	pre                 string
}

func parseVersion(s string) (version, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	core, pre := s, ""
	if i := strings.IndexByte(s, '-'); i >= 0 {
		core, pre = s[:i], s[i+1:]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return version{}, false
	}
	nums := [3]int{}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return version{}, false
		}
		nums[i] = n
	}
	return version{nums[0], nums[1], nums[2], pre}, true
}

func (v version) String() string {
	s := fmt.Sprintf("v%d.%d.%d", v.major, v.minor, v.patch)
	if v.pre != "" {
		s += "-" + v.pre
	}
	return s
}

// less orders versions; a release (no prerelease) outranks its prereleases.
func less(a, b version) bool {
	switch {
	case a.major != b.major:
		return a.major < b.major
	case a.minor != b.minor:
		return a.minor < b.minor
	case a.patch != b.patch:
		return a.patch < b.patch
	case a.pre == b.pre:
		return false
	case a.pre == "":
		return false // a is the release, ranks above b's prerelease
	case b.pre == "":
		return true
	default:
		return a.pre < b.pre
	}
}

// bump increments part and drops any prerelease, so a release tag follows from
// the latest version's core (e.g. v0.0.1-rc1 -> patch -> v0.0.2).
func bump(v version, part string) version {
	switch part {
	case "major":
		return version{v.major + 1, 0, 0, ""}
	case "minor":
		return version{v.major, v.minor + 1, 0, ""}
	default:
		return version{v.major, v.minor, v.patch + 1, ""}
	}
}

func confirm(prompt string) (bool, error) {
	fmt.Print(prompt)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return false, nil // EOF / no tty -> treat as no
	}
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "y" || line == "yes", nil
}

func gitOut(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(out)), err
}

func gitRun(args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func usage() {
	fmt.Print(`release — cut release tags for railgrid

Usage:
  release <component...|all> [flags]

Several components can be listed in one run.

Components:
  platform      v<X.Y.Z>               every image + the operator's chart + the scaffold
  auth-node     auth-node/v<X.Y.Z>     @railgrid/auth-node, at its package.json version
  actions-node  actions-node/v<X.Y.Z>  @railgrid/actions-node, at its package.json version
  all           every component
  current       print every component's latest existing tag (no changes)

Flags:
  --tag <vX.Y.Z>   set the exact version; every targeted component gets it
                   (must be ahead of each targeted component's latest tag)
  --minor          bump the platform's minor (default: patch)
  --major          bump the platform's major
  --ref <commit>   commit/ref to tag (default: HEAD)
  --dry-run        print the plan, create nothing
  -y, --yes        skip the confirmation prompt

Examples:
  release current
  release platform
  release platform --minor
  release actions-node
  release platform --tag v0.4.0
  release all --dry-run
`)
}
