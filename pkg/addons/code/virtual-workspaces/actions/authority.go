// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package actions

import "k8s.io/apimachinery/pkg/runtime/schema"

// The kinds a verb may be bound to. The addressed object is read as the
// add-on, through its export's virtual workspace (Server.read), which is the
// one door where the add-on has standing in a workspace.
var repositories = schema.GroupVersionResource{Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "repositories"}
var connections = schema.GroupVersionResource{Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "connections"}
var pullRequests = schema.GroupVersionResource{Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "pullrequests"}
