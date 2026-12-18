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

package ai

// The usage verb: ask a saved provider how much of its credential's
// allowance is left and when it comes back.
//
//	POST .../modelproviders/{name}/usage  {"input": {}}
//
// It answers {"result": probe.Usage} or {"error": ...}. A provider that does
// not report usage, and one that could not be asked, are both a result: the
// first says supported false, the second carries why in its message. The
// provider is asked when the verb is called and the answer is kept nowhere:
// nothing polls, and the provider's status is its reconciler's.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/probe"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// UsageProber asks a provider how much of a credential's allowance is left.
type UsageProber func(ctx context.Context, spec aiv1alpha1.ModelProviderSpec, credential string) probe.Usage

func (s *Server) serveUsage(w http.ResponseWriter, r *http.Request, req virtualworkspace.Request) {
	s.serveVerb(w, r, req, "ModelProvider", func(ctx context.Context) (any, *verbError) {
		if err := readUsageInput(w, r); err != nil {
			return nil, &verbError{Code: "invalid_input", Message: err.Error()}
		}
		result, verr := s.usage(ctx, r, req)
		if verr != nil {
			return nil, verr
		}
		return result, nil
	})
}

// readUsageInput reads a body that says nothing: empty, {} or {"input": {}}.
// The verb takes no input, and a member it does not know is a caller's
// mistake.
func readUsageInput(w http.ResponseWriter, r *http.Request) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTestInput))
	if err != nil {
		return errors.New("the body could not be read, or is too large")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var body struct {
		Input *struct{} `json:"input"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return errors.New(`the usage verb takes no input: the body must be {"input": {}}`)
	}
	return nil
}

func (s *Server) usage(ctx context.Context, r *http.Request, req virtualworkspace.Request) (*probe.Usage, *verbError) {
	// A host-auth provider comes back with no credential and no Secret read
	// (saved); the prober answers that it does not report usage.
	spec, credential, verr := s.saved(ctx, r, req)
	if verr != nil {
		if verr.Code == "not_found" {
			verr.Message = fmt.Sprintf("model provider %q is not there", req.Name)
		}
		return nil, verr
	}
	ask := s.opts.Usage
	if ask == nil {
		client := probe.NewHTTPClient(s.opts.AllowPrivateEndpoints)
		ask = func(ctx context.Context, spec aiv1alpha1.ModelProviderSpec, credential string) probe.Usage {
			return probe.AskUsage(ctx, client, spec, credential)
		}
	}
	result := ask(ctx, spec, credential)
	if result.Windows == nil {
		result.Windows = []probe.UsageWindow{}
	}
	return &result, nil
}
