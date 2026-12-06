// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package infrastructure

// The access verb: a one-use URL that signs a browser in to an Instance's
// private app.
//
// A person opens a private app on its URL and is signed in by the hub, which
// asks kcp whether they may get instances/access. A browser that is not a
// person's, App Studio's shared browser looking at a private preview, cannot
// sign in, so its caller asks here: kcp let it call the verb, so it may open
// the app, and the hub is asked for a handoff on its behalf. Only this
// add-on, which runs the app, may ask the hub for one.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// AccessVerb is the verb.
const AccessVerb = "access"

// HubHandoffPath is where the hub hands out a browser sign-in for one app:
// under its authentication virtual workspace, on kcp's address.
const HubHandoffPath = "/services/authentication/apps/handoff"

// AccessResult is the verb's result.
type AccessResult struct {
	// URL is what a browser opens: the app's own URL when it is public, a
	// one-use sign-in that ends on it when it is private.
	URL string `json:"url"`
	// Private is whether URL is a one-use sign-in.
	Private bool `json:"private"`
	// ExpiresAt is when a sign-in URL stops working (RFC 3339).
	ExpiresAt string `json:"expiresAt,omitempty"`
}

// Handoffs asks the hub for a one-use URL that signs a browser in to the app
// of the Instance name in cluster, served at appURL, for who.
type Handoffs interface {
	Handoff(ctx context.Context, cluster, name, appURL, who string) (string, time.Time, error)
}

// serveAccess answers the access verb on instance.
func (h *Server) serveAccess(w http.ResponseWriter, r *http.Request, caller user.Info, req verbRequest, instance *unstructured.Unstructured) {
	env := newEnvelope(r, AccessVerb, resourceRef{
		APIVersion: instancesGVR.GroupVersion().String(),
		Kind:       "Instance",
		Resource:   infrav1alpha1.InstancesResource,
		Name:       req.Name,
	})
	env.serve(w, r, 4<<10, func(ctx context.Context, _ json.RawMessage) (any, *verbError) {
		appURL, _, _ := unstructured.NestedString(instance.Object, "status", "url")
		if appURL = strings.TrimSpace(appURL); appURL == "" {
			return nil, &verbError{Code: "not_served", Message: "the instance serves no app on a URL yet", Retryable: true}
		}
		if access, _, _ := unstructured.NestedString(instance.Object, "spec", "values", "access"); access != "private" {
			return AccessResult{URL: appURL}, nil
		}
		if h.handoffs == nil {
			return nil, &verbError{Code: "unavailable", Message: "this installation has no platform sign-in for private apps"}
		}
		handoff, expires, err := h.handoffs.Handoff(ctx, req.Cluster, req.Name, appURL, caller.GetName())
		if err != nil {
			return nil, &verbError{Code: "unavailable", Message: "the hub did not hand out a sign-in: " + err.Error(), Retryable: true}
		}
		return AccessResult{URL: handoff, Private: true, ExpiresAt: expires.UTC().Format(time.RFC3339)}, nil
	})
}

// HubHandoffs asks the hub as the add-on, on the address of the add-on's own
// kcp kubeconfig, where kcp forwards it to the hub.
type HubHandoffs struct {
	client *http.Client
	url    string
}

// NewHubHandoffs asks the hub that config's kcp forwards to.
func NewHubHandoffs(config *rest.Config) (*HubHandoffs, error) {
	host, err := url.Parse(config.Host)
	if err != nil || host.Scheme == "" || host.Host == "" {
		return nil, fmt.Errorf("the add-on's kubeconfig names no usable kcp address %q", config.Host)
	}
	client, err := rest.HTTPClientFor(rest.CopyConfig(config))
	if err != nil {
		return nil, err
	}
	return &HubHandoffs{client: client, url: host.Scheme + "://" + host.Host + HubHandoffPath}, nil
}

// Handoff asks the hub for a handoff.
func (h *HubHandoffs) Handoff(ctx context.Context, cluster, name, appURL, who string) (string, time.Time, error) {
	body, err := json.Marshal(map[string]string{"cluster": cluster, "name": name, "url": appURL, "user": who})
	if err != nil {
		return "", time.Time{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, bytes.NewReader(body))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return "", time.Time{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if err != nil {
		return "", time.Time{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return "", time.Time{}, fmt.Errorf("the hub answered %d", resp.StatusCode)
	}
	var answer struct {
		URL       string    `json:"url"`
		ExpiresAt time.Time `json:"expiresAt"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.URL == "" {
		return "", time.Time{}, fmt.Errorf("the hub's answer could not be read")
	}
	return answer.URL, answer.ExpiresAt, nil
}
