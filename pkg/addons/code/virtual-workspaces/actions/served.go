// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package actions

import "sort"

// The resources the verbs hang off, as they appear in a path.
const (
	RepositoriesResource = "repositories"
	ConnectionsResource  = "connections"
	PullRequestsResource = "pullrequests"
)

// Served is the closed {resource} x {verb} table of what this package answers:
// every verb is also a "<resource>/<verb>" entry of the add-on's APIExport
// (assets/kcp/apiexport.yaml), which is what makes kcp forward it. A test
// compares the two.
func Served() map[string][]string {
	out := map[string][]string{}
	for verb := range served {
		out[RepositoriesResource] = append(out[RepositoriesResource], verb)
	}
	for verb := range connectionActions {
		out[ConnectionsResource] = append(out[ConnectionsResource], verb)
	}
	for verb := range pullRequestActions {
		out[PullRequestsResource] = append(out[PullRequestsResource], verb)
	}
	for _, verbs := range out {
		sort.Strings(verbs)
	}
	return out
}

// Serves reports whether this package answers {resource}/{verb}.
func Serves(resource, verb string) bool {
	switch resource {
	case RepositoriesResource:
		_, ok := served[verb]
		return ok
	case ConnectionsResource:
		_, ok := connectionActions[verb]
		return ok
	case PullRequestsResource:
		_, ok := pullRequestActions[verb]
		return ok
	}
	return false
}
