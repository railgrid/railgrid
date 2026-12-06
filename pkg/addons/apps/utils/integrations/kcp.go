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

package integrations

// Reaching kcp as a project: reading the catalog of a workspace, and
// calling an approved action. Every request carries a token of the
// Project's ServiceAccount and nothing else, so kcp decides each one on
// what the Project's role grants (Grants, ReadCatalog,
// workloadidentity.FindAddons): the add-on lends the project no authority
// of its own.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"k8s.io/client-go/rest"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// MaxResultBytes bounds what an action may answer.
const MaxResultBytes = 4 << 20

// CallTimeout bounds one action call.
const CallTimeout = 2 * time.Minute

// KCP reaches kcp's front door with a bearer.
type KCP struct {
	base   *url.URL
	client *http.Client
}

// NewKCP reaches kcp at config's host, trusting it as config does, without
// config's credential: every request carries the bearer it is given.
func NewKCP(config *rest.Config) (*KCP, error) {
	anonymous := rest.AnonymousClientConfig(config)
	transport, err := rest.TransportFor(anonymous)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(anonymous.Host)
	if err != nil {
		return nil, err
	}
	// The add-on's kubeconfig addresses its own workspace; a project's
	// requests address the project's.
	if i := strings.Index(base.Path, "/clusters/"); i >= 0 {
		base.Path = base.Path[:i]
	}
	base.Path = strings.TrimSuffix(base.Path, "/")
	return &KCP{base: base, client: &http.Client{Transport: transport, Timeout: CallTimeout}}, nil
}

// NewKCPFor reaches kcp at base with client, for tests.
func NewKCPFor(base string, client *http.Client) (*KCP, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return &KCP{base: u, client: client}, nil
}

// StatusError is kcp, or the add-on behind it, answering a status that is
// not a success.
type StatusError struct {
	Path   string
	Status int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: kcp answered %d %s", e.Path, e.Status, http.StatusText(e.Status))
}

// StatusOf is err's status, if it is a StatusError.
func StatusOf(err error) (int, bool) {
	var s *StatusError
	if errors.As(err, &s) {
		return s.Status, true
	}
	return 0, false
}

func (k *KCP) url(cluster, path string, query url.Values) string {
	u := *k.base
	u.Path = k.base.Path + "/clusters/" + cluster + "/" + path
	u.RawQuery = query.Encode()
	return u.String()
}

func (k *KCP) get(ctx context.Context, cluster, path string, query url.Values, bearer string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url(cluster, path, query), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := k.client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return &StatusError{Path: path, Status: resp.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(into)
}

// Discover reads, as bearer, what Build makes the catalog of: the
// workspace's add-on bindings with their groups and the kinds of their
// resources, and the verbs the workspace's tools role lists. What could not
// be read of one add-on is an issue, and the rest is read on; failing to
// read the bindings or the role is an error.
func (k *KCP) Discover(ctx context.Context, cluster, bearer string) ([]Bound, []VerbRule, []DiscoveryIssue, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Reference struct {
					Export struct {
						Name string `json:"name"`
					} `json:"export"`
				} `json:"reference"`
			} `json:"spec"`
			Status struct {
				Phase          string `json:"phase"`
				BoundResources []struct {
					Group    string `json:"group"`
					Resource string `json:"resource"`
				} `json:"boundResources"`
			} `json:"status"`
		} `json:"items"`
	}
	query := url.Values{"labelSelector": {extensionsv1alpha1.AddonLabel}}
	if err := k.get(ctx, cluster, "apis/apis.kcp.io/v1alpha2/apibindings", query, bearer, &list); err != nil {
		return nil, nil, nil, fmt.Errorf("listing the workspace's add-ons as the project: %w", err)
	}
	var role struct {
		Rules []struct {
			APIGroups []string `json:"apiGroups"`
			Resources []string `json:"resources"`
		} `json:"rules"`
	}
	if err := k.get(ctx, cluster, "apis/rbac.authorization.k8s.io/v1/clusterroles/"+WorkspaceToolsRole, nil, bearer, &role); err != nil {
		return nil, nil, nil, fmt.Errorf("reading the workspace's tools role as the project: %w", err)
	}
	var verbs []VerbRule
	for _, rule := range role.Rules {
		for _, group := range rule.APIGroups {
			for _, resource := range rule.Resources {
				parent, verb, ok := strings.Cut(resource, "/")
				if !ok || parent == "" || verb == "" || verb == "status" || verb == "scale" || strings.Contains(verb, "/") {
					continue
				}
				verbs = append(verbs, VerbRule{Group: group, Resource: parent, Verb: verb})
			}
		}
	}
	var issues []DiscoveryIssue
	bound := make([]Bound, 0, len(list.Items))
	for _, item := range list.Items {
		b := Bound{
			Name: item.Metadata.Name, Export: item.Spec.Reference.Export.Name, Ready: item.Status.Phase == "Bound",
			Groups: map[string]string{}, Resources: map[string][]string{}, Kinds: map[string]string{},
		}
		for _, r := range item.Status.BoundResources {
			b.Groups[r.Group] = ""
			b.Resources[r.Group] = append(b.Resources[r.Group], r.Resource)
		}
		groups := make([]string, 0, len(b.Groups))
		for group := range b.Groups {
			groups = append(groups, group)
		}
		sort.Strings(groups)
		for _, group := range groups {
			version, kinds, err := k.kinds(ctx, cluster, group, bearer)
			if err != nil {
				issues = append(issues, DiscoveryIssue{Code: "discovery_failed", Message: err.Error(), Provider: b.Name})
				continue
			}
			b.Groups[group] = version
			for resource, kind := range kinds {
				b.Kinds[group+"/"+resource] = kind
			}
		}
		bound = append(bound, b)
	}
	return bound, verbs, issues, nil
}

// kinds is the version kcp prefers of group and the kind of each of its
// resources there.
func (k *KCP) kinds(ctx context.Context, cluster, group, bearer string) (string, map[string]string, error) {
	var apiGroup struct {
		PreferredVersion struct {
			Version string `json:"version"`
		} `json:"preferredVersion"`
	}
	if err := k.get(ctx, cluster, "apis/"+group, nil, bearer, &apiGroup); err != nil {
		return "", nil, err
	}
	version := apiGroup.PreferredVersion.Version
	if version == "" {
		return "", nil, fmt.Errorf("kcp names no version of %s", group)
	}
	var resources struct {
		Resources []struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"resources"`
	}
	if err := k.get(ctx, cluster, "apis/"+group+"/"+version, nil, bearer, &resources); err != nil {
		return "", nil, err
	}
	out := map[string]string{}
	for _, r := range resources.Resources {
		if !strings.Contains(r.Name, "/") && r.Kind != "" {
			out[r.Name] = r.Kind
		}
	}
	return version, out, nil
}

// Answer is what an action answered: its status, and its result or its
// error, unwrapped from the serving add-on's envelope when it answered one.
type Answer struct {
	Status int
	Result json.RawMessage
	Error  *AnswerError
}

// AnswerError is an action's failure as the serving add-on described it.
type AnswerError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// Call posts body to verb on the object name of the resource
// group/version/resource, as bearer. A status kcp or the add-on answered is
// an Answer, whatever it is; only a request that got no answer is an error.
func (k *KCP) Call(ctx context.Context, cluster, bearer, group, version, resource, name, verb string, body json.RawMessage) (Answer, error) {
	path := "apis/" + group + "/" + version + "/" + resource + "/" + url.PathEscape(name) + "/" + verb
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.url(cluster, path, nil), bytes.NewReader(body))
	if err != nil {
		return Answer{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := k.client.Do(req)
	if err != nil {
		return Answer{}, fmt.Errorf("POST %s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResultBytes+1))
	if err != nil {
		return Answer{}, fmt.Errorf("POST %s: %w", path, err)
	}
	if len(raw) > MaxResultBytes {
		return Answer{Status: http.StatusBadGateway, Error: &AnswerError{Code: "ResultTooLarge", Message: fmt.Sprintf("the action answered more than %d bytes", MaxResultBytes)}}, nil
	}
	return answerOf(resp.StatusCode, raw), nil
}

// answerOf reads an add-on's answer: its envelope's result or error when it
// is one, a Kubernetes Status as an error, any other JSON as the result,
// anything else as text.
func answerOf(status int, raw []byte) Answer {
	ok := status >= 200 && status < 300
	trimmed := bytes.TrimSpace(raw)
	var envelope struct {
		Kind    string          `json:"kind"`
		Result  json.RawMessage `json:"result"`
		Error   *AnswerError    `json:"error"`
		Message string          `json:"message"`
		Reason  string          `json:"reason"`
	}
	if json.Valid(trimmed) && len(trimmed) > 0 && trimmed[0] == '{' && json.Unmarshal(trimmed, &envelope) == nil {
		switch {
		case envelope.Error != nil:
			return Answer{Status: status, Error: envelope.Error}
		case envelope.Kind == "Status" && !ok:
			return Answer{Status: status, Error: &AnswerError{Code: envelope.Reason, Message: envelope.Message}}
		case envelope.Result != nil:
			if ok {
				return Answer{Status: status, Result: envelope.Result}
			}
		}
	}
	if ok {
		if len(trimmed) == 0 {
			return Answer{Status: status, Result: json.RawMessage(`{}`)}
		}
		if json.Valid(trimmed) {
			return Answer{Status: status, Result: json.RawMessage(trimmed)}
		}
		text, _ := json.Marshal(string(trimmed))
		return Answer{Status: status, Result: text}
	}
	message := strings.TrimSpace(string(trimmed))
	if len(message) > 512 {
		message = message[:512]
	}
	if message == "" {
		message = http.StatusText(status)
	}
	return Answer{Status: status, Error: &AnswerError{Code: strings.ReplaceAll(http.StatusText(status), " ", ""), Message: message, Retryable: status >= 500}}
}
