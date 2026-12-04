// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package mcpserver

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Callers hands out clients acting as the caller in one workspace.
type Callers interface {
	For(cluster, token string) (dynamic.Interface, error)
}

// CallersFor acts as the caller on kcp: base is the add-on's own kubeconfig,
// whose address and trust say where kcp is and how to verify it. None of its
// credentials travel: each client carries the caller's bearer and nothing
// else, so a tool call without one fails instead of acting as the add-on.
func CallersFor(base *rest.Config) (Callers, error) {
	u, err := url.Parse(base.Host)
	if err != nil {
		return nil, fmt.Errorf("the add-on's kcp address %q: %w", base.Host, err)
	}
	// The add-on's kubeconfig addresses its own workspace; a caller's client
	// addresses theirs.
	if i := strings.Index(u.Path, "/clusters/"); i >= 0 {
		u.Path = u.Path[:i]
	}
	return callers{
		host: strings.TrimRight(u.String(), "/"),
		tls: rest.TLSClientConfig{
			Insecure: base.Insecure, ServerName: base.ServerName, CAFile: base.CAFile, CAData: base.CAData,
		},
	}, nil
}

type callers struct {
	host string
	tls  rest.TLSClientConfig
}

func (c callers) For(cluster, token string) (dynamic.Interface, error) {
	if !virtualworkspace.IsClusterID(cluster) {
		return nil, fmt.Errorf("%q is not a kcp logical-cluster ID", cluster)
	}
	if token == "" {
		return nil, errors.New("no bearer to act on the caller's behalf with")
	}
	return dynamic.NewForConfig(&rest.Config{Host: c.host + "/clusters/" + cluster, BearerToken: token, TLSClientConfig: c.tls})
}
