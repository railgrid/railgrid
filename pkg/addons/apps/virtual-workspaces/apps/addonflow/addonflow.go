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

// Package addonflow requests the development AddonRequest for a project just
// created from an add-on Template, acting as the caller in the workspace.
package addonflow

import (
	"context"
	"time"

	"k8s.io/apiserver/pkg/authentication/user"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
)

// developmentWait bounds how long a request waits for the hub to name the
// development add-on; it does so on its first pass.
const developmentWait = 20 * time.Second

// Server handles add-on project development requests.
type Server struct {
	callers addonrequests.Callers
}

// New builds the server on callers.
func New(callers addonrequests.Callers) *Server {
	return &Server{callers: callers}
}

// DevelopmentAddon asks, as caller, for the development add-on of p, a
// project just created from an add-on Template, and answers the request once
// the hub has named the add-on (projects.Options.DevelopmentAddon).
func (s *Server) DevelopmentAddon(ctx context.Context, cluster string, caller user.Info, p *appsv1alpha1.Project) (*extensionsv1alpha1.AddonRequest, error) {
	c, err := s.callers(cluster, caller)
	if err != nil {
		return nil, err
	}
	return addonrequests.RetryDevelopment(ctx, c, caller.GetName(), p, developmentWait)
}
