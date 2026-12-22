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

package codex

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// prepareEnvironment checks host prerequisites before spending a model turn.
func (a *Adapter) prepareEnvironment(ctx context.Context) error {
	for _, endpoint := range a.cfg.RegistryURLs {
		if err := checkRegistry(ctx, endpoint); err != nil {
			return err
		}
	}
	return nil
}

func checkRegistry(ctx context.Context, endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("codex registry preflight requires an HTTPS URL without credentials, query or fragment")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.String(), nil)
	if err != nil {
		return fmt.Errorf("codex registry preflight: invalid request")
	}
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("codex registry preflight failed for %s: %w", u.Host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return fmt.Errorf("codex registry preflight failed for %s: HTTP %d", u.Host, resp.StatusCode)
	}
	return nil
}

func (a *Adapter) launchEnv() []string {
	return a.launchEnvForHome(a.cfg.Home)
}

func (a *Adapter) launchEnvForHome(home string) []string {
	return a.cfg.Environment.Apply(safeHostEnv(home))
}
