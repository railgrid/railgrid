// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package infrastructure

import (
	"context"

	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// ReviewsFor reviews callers in the workspace config addresses directly, and
// in every other one through clusters: the add-on's own binding of its
// export never becomes Ready, because the Template CRD holds the name
// templates there (virtualworkspace.OwnWorkspaceReviews).
func ReviewsFor(ctx context.Context, config *rest.Config, clusters virtualworkspace.Clusters) (virtualworkspace.Reviews, error) {
	return virtualworkspace.OwnWorkspaceReviews(ctx, config, clusters)
}
