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

package verbs

import (
	"context"
	"fmt"

	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
)

type callCodeConfigs struct{ call Call }

func (c callCodeConfigs) Config(_ context.Context, cluster string) (*rest.Config, error) {
	if cluster != c.call.Cluster || c.call.Workspace.Config == nil {
		return nil, fmt.Errorf("workspace %s is not the one the verb is for", cluster)
	}
	return c.call.Workspace.Config, nil
}

// CodeConfigs returns a codecommit.Configs scoped to the call's workspace.
func (c Call) CodeConfigs() codecommit.Configs {
	return callCodeConfigs{call: c}
}

// CheckoutRepository reads a repository's tree through the code add-on's
// checkout verb, as the add-on, on the call's workspace.
func (c Call) CheckoutRepository(ctx context.Context, req codecommit.CheckoutRequest) (codecommit.Checkout, error) {
	return (&codecommit.Client{Configs: c.CodeConfigs()}).Checkout(ctx, req)
}
