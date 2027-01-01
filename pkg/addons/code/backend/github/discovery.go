// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package github

import (
	"context"
	"errors"
	"strconv"
	"strings"

	gogithub "github.com/google/go-github/v66/github"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
)

const (
	repositoryPageSize = 100
	// maxRepositoryPage bounds how deep a caller can page.
	maxRepositoryPage = 1000
	// maxDescription bounds a description, in runes, so a full page stays
	// well inside a verb's output limit.
	maxDescription = 200
)

// ListRepositories is one page of the repositories the Connection's credential
// reaches. For a GitHub App that is what its installation was granted; for a
// token, everything its account can see, most recently updated first.
func (b *Backend) ListRepositories(ctx context.Context, conn *api.Connection, cred backend.Credential, after string) (*backend.AvailableRepositoryList, error) {
	// The continue token is the page to read: GitHub pages by number.
	page := 1
	if after != "" {
		var err error
		if page, err = strconv.Atoi(after); err != nil || strconv.Itoa(page) != after || page < 1 || page > maxRepositoryPage {
			return nil, errors.New("invalid repository listing")
		}
	}
	client, err := b.client(ctx, cred, conn.Spec.BaseURL)
	if err != nil {
		return nil, err
	}
	options := gogithub.ListOptions{Page: page, PerPage: repositoryPageSize}
	var found []*gogithub.Repository
	var response *gogithub.Response
	if conn.Spec.Type == api.CredentialTypeGitHubApp {
		var installed *gogithub.ListRepositories
		installed, response, err = client.Apps.ListRepos(ctx, &options)
		if installed != nil {
			found = installed.Repositories
		}
	} else {
		found, response, err = client.Repositories.ListByAuthenticatedUser(ctx, &gogithub.RepositoryListByAuthenticatedUserOptions{
			Affiliation: "owner,collaborator,organization_member",
			Sort:        "updated",
			ListOptions: options,
		})
	}
	if err != nil {
		return nil, classify(response, err)
	}
	result := &backend.AvailableRepositoryList{Items: []backend.AvailableRepository{}}
	for _, repo := range found {
		if repo.GetOwner().GetLogin() == "" || repo.GetName() == "" {
			return nil, errors.New("invalid repository observation")
		}
		description := []rune(strings.ToValidUTF8(repo.GetDescription(), ""))
		if len(description) > maxDescription {
			description = description[:maxDescription]
		}
		result.Items = append(result.Items, backend.AvailableRepository{
			Owner:       repo.GetOwner().GetLogin(),
			Name:        repo.GetName(),
			Private:     repo.GetPrivate(),
			Archived:    repo.GetArchived(),
			Fork:        repo.GetFork(),
			Description: string(description),
		})
	}
	if response != nil && response.NextPage > page && response.NextPage <= maxRepositoryPage {
		result.Metadata.Continue = strconv.Itoa(response.NextPage)
	}
	return result, nil
}
