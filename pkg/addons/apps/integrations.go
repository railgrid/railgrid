// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package main

import (
	"fmt"
	"os"

	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/apps/controllers"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/integrations"
	appsintegrations "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/integrations"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// newIntegrations is a project's integrations with other add-ons' objects:
// the verbs and the assistant's tools, which read the action catalog and
// call actions as the Project, through kcp at config's address, with tokens
// of its ServiceAccount. RAILGRID_ACTIONS_EXTERNAL_URL is where the
// generated application reaches kcp, App Studio's setting.
func newIntegrations(clusters virtualworkspace.Clusters, config *rest.Config) (*appsintegrations.Server, error) {
	external, err := actionsExternalURL()
	if err != nil {
		return nil, err
	}
	kcp, err := integrations.NewKCP(config)
	if err != nil {
		return nil, fmt.Errorf("reaching kcp for integrations: %w", err)
	}
	return appsintegrations.New(appsintegrations.Options{
		Identities:     workloadidentity.NewIdentities(clusters, controllers.ProjectIdentityPrefix),
		KCP:            kcp,
		Reviewer:       virtualworkspace.NewReviewer(virtualworkspace.ReviewsFromClusters(clusters)),
		IdentityPrefix: controllers.ProjectIdentityPrefix,
		ExternalURL:    external,
	}), nil
}

// actionsExternalURL is RAILGRID_ACTIONS_EXTERNAL_URL, checked: where the
// generated application reaches kcp, or "" when it is not set.
func actionsExternalURL() (string, error) {
	return integrations.ValidateExternalURL(os.Getenv("RAILGRID_ACTIONS_EXTERNAL_URL"))
}

// actionsAddress is where the generated application reaches kcp, and the CA
// bundle it trusts kcp's certificate with there: the one the add-on trusts
// kcp with itself (config's). No address, no bundle.
func actionsAddress(config *rest.Config) (string, string, error) {
	external, err := actionsExternalURL()
	if err != nil || external == "" {
		return "", "", err
	}
	bundle, err := integrations.CABundle(config)
	if err != nil {
		return "", "", err
	}
	return external, bundle, nil
}
