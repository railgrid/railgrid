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

package edges

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"k8s.io/apiserver/pkg/authentication/request/headerrequest"
	"k8s.io/apiserver/pkg/authentication/user"
)

// The headers kcp names the caller in: the Kubernetes request-header
// convention, at its default names.
var (
	userHeaders  = []string{"X-Remote-User"}
	groupHeaders = []string{"X-Remote-Group"}
	extraHeaders = []string{"X-Remote-Extra-"}
)

var (
	// ErrBadPath is a path that is not a verb of this API.
	ErrBadPath = errors.New("not a verb path")
	// ErrNoCaller is a request that does not say who asked.
	ErrNoCaller = errors.New("no caller identity on the request")
	// ErrDenied is a caller who may not see the object the verb is on. It is
	// answered as not found, the same as an object that is not there.
	ErrDenied = errors.New("denied")
)

// Request is one verb on one object, or, with no Name and Verb, a resource of
// the workspace.
type Request struct {
	// ClusterID is the kcp logical cluster of the workspace the object is in.
	ClusterID string
	Resource  string
	Name      string
	Verb      string
	// Tail is the rest of the path after the verb, without a leading slash.
	Tail string
}

// IsResource reports whether the request addresses a resource of the
// workspace rather than a verb on one object.
func (r Request) IsResource() bool { return r.Name == "" && r.Verb == "" }

var clusterIDPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// IsClusterID reports whether s can be a kcp logical cluster name. A
// workspace path (root:org:team) is not one.
func IsClusterID(s string) bool { return clusterIDPattern.MatchString(s) }

func validSegment(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 253 {
		return false
	}
	return url.PathEscape(s) == s
}

// Parse reads the verb r addresses in group/version, or the workspace
// resource: a path of exactly six segments names a resource, one of eight or
// more a verb on an object. The path is taken as sent, never cleaned, so "..",
// "//" and an encoded separator are refused rather than reinterpreted.
func Parse(r *http.Request, group, version string) (Request, error) {
	if r.URL.RawPath != "" {
		return Request{}, ErrBadPath
	}
	segments := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(segments) < 6 || segments[0] != "clusters" || segments[2] != "apis" || segments[3] != group || segments[4] != version {
		return Request{}, ErrBadPath
	}
	if len(segments) == 6 {
		req := Request{ClusterID: segments[1], Resource: segments[5]}
		if !IsClusterID(req.ClusterID) || !validSegment(req.Resource) {
			return Request{}, ErrBadPath
		}
		return req, nil
	}
	if len(segments) < 8 {
		return Request{}, ErrBadPath
	}
	req := Request{
		ClusterID: segments[1],
		Resource:  segments[5],
		Name:      segments[6],
		Verb:      segments[7],
		Tail:      strings.Join(segments[8:], "/"),
	}
	if !IsClusterID(req.ClusterID) || !validSegment(req.Resource) || !validSegment(req.Name) || !validSegment(req.Verb) {
		return Request{}, ErrBadPath
	}
	return req, nil
}

// Path is the path of a verb, or of a workspace resource, relative to kcp.
// Parse reads it back.
func Path(group, version string, r Request) (string, error) {
	if !IsClusterID(r.ClusterID) || !validSegment(r.Resource) {
		return "", ErrBadPath
	}
	if r.IsResource() {
		if r.Tail != "" {
			return "", ErrBadPath
		}
		return strings.Join([]string{"", "clusters", r.ClusterID, "apis", group, version, r.Resource}, "/"), nil
	}
	if !validSegment(r.Name) || !validSegment(r.Verb) {
		return "", ErrBadPath
	}
	path := strings.Join([]string{"", "clusters", r.ClusterID, "apis", group, version, r.Resource, r.Name, r.Verb}, "/")
	if r.Tail != "" {
		for _, segment := range strings.Split(r.Tail, "/") {
			if !validSegment(segment) {
				return "", ErrBadPath
			}
		}
		path += "/" + r.Tail
	}
	return path, nil
}

// Caller is who the request's X-Remote-User, X-Remote-Group and
// X-Remote-Extra-* headers name, or nil. It takes those headers off the
// request, together with Authorization. Whether the name is believed is the
// caller's to decide: see authenticate.
func Caller(r *http.Request) (user.Info, error) {
	authenticator, err := headerrequest.New(userHeaders, nil, groupHeaders, extraHeaders)
	if err != nil {
		return nil, err
	}
	response, ok, err := authenticator.AuthenticateRequest(r)
	r.Header.Del("Authorization")
	if err != nil || !ok || response.User.GetName() == "" {
		return nil, ErrNoCaller
	}
	return response.User, nil
}

// WriteError answers a request that Parse, Caller or the gate refused.
func WriteError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrNoCaller):
		status = http.StatusUnauthorized
	case errors.Is(err, ErrBadPath):
		status = http.StatusBadRequest
	case errors.Is(err, ErrDenied):
		status = http.StatusNotFound
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, http.StatusText(status), status)
}
