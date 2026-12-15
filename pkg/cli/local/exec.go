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

package local

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// tools are the commands local up drives. Each is looked up before anything
// is changed, so a missing one fails the command at once.
var tools = []string{"docker", "kind", "kubectl", "helm"}

func checkTools() error {
	var missing []string
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("railgrid local needs %s on PATH", strings.Join(missing, ", "))
	}
	return nil
}

// runner runs the tools against the local cluster's kubeconfig.
type runner struct {
	kubeconfig string
}

// run runs name with args, stdin as its input, and returns its output. A
// failure carries what the command wrote to stderr.
func (r *runner) run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
	}
	return stdout.Bytes(), nil
}

func (r *runner) kubectl(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return r.run(ctx, stdin, "kubectl", append([]string{"--kubeconfig", r.kubeconfig}, args...)...)
}

func (r *runner) helm(ctx context.Context, args ...string) ([]byte, error) {
	return r.run(ctx, nil, "helm", append([]string{"--kubeconfig", r.kubeconfig}, args...)...)
}

// apply applies manifests server side, as railgrid local.
func (r *runner) apply(ctx context.Context, manifests []byte) error {
	_, err := r.kubectl(ctx, manifests, "apply", "--server-side", "--force-conflicts", "--field-manager", "railgrid-local", "-f", "-")
	return err
}
