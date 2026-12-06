// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package mcpserver

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Callers hands out clients acting as the caller in one workspace, and calls
// the add-on's verbs there the way any client does: through kcp.
type Callers interface {
	For(cluster string, caller user.Info) (dynamic.Interface, error)
	VerbCaller
}

// CallersFor acts as the caller on kcp: base is the add-on's own kubeconfig,
// and each client asks kcp, as the add-on, to be taken for the caller in
// their workspace (virtualworkspace.CallerConfig). What a tool does is what
// the caller may do there; a tool call without a caller fails instead of
// acting as the add-on.
func CallersFor(base *rest.Config) (Callers, error) {
	return callers{base: base}, nil
}

type callers struct {
	base *rest.Config
}

func (c callers) For(cluster string, caller user.Info) (dynamic.Interface, error) {
	config, err := virtualworkspace.CallerConfig(c.base, cluster, caller)
	if err != nil {
		return nil, err
	}
	return dynamic.NewForConfig(config)
}

// DoVerb sends a verb request to kcp as the caller. path is the whole kube
// path, /clusters/<cluster> included; headers never carry a credential: the
// request is the add-on's, made for the caller. The caller owns the response
// body.
func (c callers) DoVerb(ctx context.Context, caller user.Info, method, path string, body io.Reader, headers http.Header) (*http.Response, error) {
	cluster, _, ok := strings.Cut(strings.TrimPrefix(path, "/clusters/"), "/")
	if !ok || !strings.HasPrefix(path, "/clusters/") {
		return nil, fmt.Errorf("verb path %q is not under /clusters/<cluster>/", path)
	}
	config, err := virtualworkspace.CallerConfig(c.base, cluster, caller)
	if err != nil {
		return nil, err
	}
	host := strings.TrimSuffix(config.Host, "/clusters/"+cluster)
	transport, err := rest.TransportFor(config)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, host+path, body)
	if err != nil {
		return nil, fmt.Errorf("verb request: %w", err)
	}
	for name, values := range headers {
		if strings.EqualFold(name, "Authorization") || strings.HasPrefix(http.CanonicalHeaderKey(name), "Impersonate-") {
			continue
		}
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("verb %s %s: %w", method, path, err)
	}
	return resp, nil
}
