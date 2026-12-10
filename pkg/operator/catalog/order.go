// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package catalog

import (
	"fmt"
	"slices"
	"strings"
)

// Order sorts names, a set of add-ons to install together, so that each
// comes after every add-on it requires: the order their inits run in. Among
// add-ons that do not depend on each other, the order of names is kept.
//
// An add-on the catalog does not know, a required add-on that is not in the
// set, and add-ons that require each other in a circle are errors.
func Order(names []string) ([]string, error) {
	return order(names, func(name string) ([]string, bool) {
		entry, ok := Get(name)
		if !ok {
			return nil, false
		}
		deps := slices.Clone(entry.Requires)
		for _, opt := range entry.OptionalRequires {
			if slices.Contains(names, opt) && !slices.Contains(deps, opt) {
				deps = append(deps, opt)
			}
		}
		return deps, true
	})
}

// order is Order over any requires function, which also says whether it
// knows the name.
func order(names []string, requires func(string) ([]string, bool)) ([]string, error) {
	var set []string
	for _, name := range names {
		if !slices.Contains(set, name) {
			set = append(set, name)
		}
	}
	needs := map[string][]string{}
	for _, name := range set {
		required, known := requires(name)
		if !known {
			return nil, fmt.Errorf("unknown add-on %q", name)
		}
		for _, r := range required {
			if !slices.Contains(set, r) {
				return nil, fmt.Errorf("add-on %q requires %q, which is not installed with it", name, r)
			}
		}
		needs[name] = required
	}

	// Each round places the add-ons whose requirements are all placed. A
	// round that places none has only add-ons waiting on each other left.
	var ordered []string
	for len(ordered) < len(set) {
		placed := false
		for _, name := range set {
			if slices.Contains(ordered, name) {
				continue
			}
			if slices.ContainsFunc(needs[name], func(r string) bool { return !slices.Contains(ordered, r) }) {
				continue
			}
			ordered = append(ordered, name)
			placed = true
		}
		if !placed {
			var stuck []string
			for _, name := range set {
				if !slices.Contains(ordered, name) {
					stuck = append(stuck, name)
				}
			}
			return nil, fmt.Errorf("add-ons require each other in a circle: %s", strings.Join(cycle(stuck, needs), " -> "))
		}
	}
	return ordered, nil
}

// cycle is one circle among stuck, every one of which requires another of
// them: it follows requirements from the first until a name repeats.
func cycle(stuck []string, needs map[string][]string) []string {
	path := []string{stuck[0]}
	for {
		current := path[len(path)-1]
		var next string
		for _, r := range needs[current] {
			if slices.Contains(stuck, r) {
				next = r
				break
			}
		}
		if at := slices.Index(path, next); at >= 0 {
			return append(path[at:], next)
		}
		path = append(path, next)
	}
}
