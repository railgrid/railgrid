// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package infrastructure

import (
	"errors"
	"net/url"
	"strings"

	"k8s.io/apiserver/pkg/authentication/user"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// ComponentQuery is the query parameter that names the component of an
// Instance a verb addresses (?component=app). It addresses the object, not
// the verb, so it is the only part of the query the add-on reads.
const ComponentQuery = "component"

// clusterNameExtra is the user extra kcp puts a ServiceAccount's logical
// cluster in.
const clusterNameExtra = "authentication.kcp.io/cluster-name"

// The headers kcp names a caller in, forwarded to the add-on. None of them
// reaches the runtime.
const (
	headerRemoteUser        = "X-Remote-User"
	headerRemoteGroup       = "X-Remote-Group"
	headerRemoteExtraPrefix = "X-Remote-Extra-"
	headerHops              = "X-Kcp-Internal-Proxy-Hops"
)

// errBadComponent is a component query that does not name one component.
var errBadComponent = errors.New("not a component of an instance")

// verbRequest is one verb on one Instance: the route the add-on's server
// parsed and authorized, and the component the query names, or "".
type verbRequest struct {
	virtualworkspace.Request
	Component string
}

// componentOf is the one component the query names. Two of them, or one that
// is not a plain path segment, is not an address.
func componentOf(query url.Values) (string, error) {
	values := query[ComponentQuery]
	switch len(values) {
	case 0:
		return "", nil
	case 1:
	default:
		return "", errBadComponent
	}
	c := values[0]
	if c == "" || c == "." || c == ".." || len(c) > 63 || url.PathEscape(c) != c || strings.Contains(c, "/") {
		return "", errBadComponent
	}
	return c, nil
}

// clusterOf is the logical cluster a caller's ServiceAccount lives in, or ""
// for a caller that is not one.
func clusterOf(caller user.Info) string {
	for _, v := range caller.GetExtra()[clusterNameExtra] {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
