// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package mcpserver

import (
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Callers hands out clients acting as the caller in one workspace.
type Callers interface {
	For(cluster string, caller user.Info) (dynamic.Interface, error)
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
