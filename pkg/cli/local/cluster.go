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
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The kind cluster: one node, a container of the container runtime, with one
// port of the host's loopback mapped to the Gateway's NodePort.

func (e *environment) kindClusterExists(ctx context.Context) (bool, error) {
	out, err := e.run(ctx, nil, "kind", "get", "clusters")
	if err != nil {
		return false, err
	}
	return slices.Contains(strings.Fields(string(out)), e.cluster), nil
}

// nodeRunning says whether the cluster's node container runs: it is stopped
// by local stop, and by the container runtime stopping (a restart of the
// computer).
func (e *environment) nodeRunning(ctx context.Context) (bool, error) {
	out, err := e.run(ctx, nil, e.rt, "inspect", "--format", "{{.State.Running}}", e.node())
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == "true", nil
}

// nodePort is the host port kind mapped to the Gateway when it made the
// cluster: the one port of 127.0.0.1 in the NodePort range. It is the
// cluster's, kept for its life, whatever --port says later.
func (e *environment) nodePort(ctx context.Context) (int, error) {
	out, err := e.run(ctx, nil, e.rt, "inspect", "--format", "{{json .HostConfig.PortBindings}}", e.node())
	if err != nil {
		return 0, err
	}
	return gatewayPort(out)
}

// gatewayPort reads the port bindings of the node: the container port in the
// NodePort range, which kind's config maps to the same host port.
func gatewayPort(data []byte) (int, error) {
	var bindings map[string][]struct {
		HostIP   string `json:"HostIp"`
		HostPort string `json:"HostPort"`
	}
	if err := json.Unmarshal(data, &bindings); err != nil {
		return 0, fmt.Errorf("reading the node's ports: %w", err)
	}
	for containerPort, hosts := range bindings {
		port, err := strconv.Atoi(strings.TrimSuffix(containerPort, "/tcp"))
		if err != nil || port < nodePortMin || port > nodePortMax {
			continue
		}
		for _, h := range hosts {
			if p, err := strconv.Atoi(h.HostPort); err == nil {
				return p, nil
			}
		}
	}
	return 0, fmt.Errorf("the node maps no port of %d-%d", nodePortMin, nodePortMax)
}

// ensureCluster creates the kind cluster, or starts its node when it is
// stopped, and writes its kubeconfig to the state directory.
func (e *environment) ensureCluster(ctx context.Context) error {
	exists, err := e.kindClusterExists(ctx)
	if err != nil {
		return err
	}
	if exists {
		running, err := e.nodeRunning(ctx)
		if err != nil {
			return err
		}
		if !running {
			e.ui.note("starting the stopped cluster")
			if _, err := e.run(ctx, nil, e.rt, "start", e.node()); err != nil {
				return err
			}
		}
		return e.writeKubeconfig(ctx)
	}

	e.fresh = true
	config := fmt.Sprintf(`kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraPortMappings:
      - containerPort: %[1]d
        hostPort: %[1]d
        listenAddress: 127.0.0.1
        protocol: TCP
`, e.Port)
	if _, err := e.run(ctx, []byte(config), "kind", "create", "cluster", "--name", e.cluster,
		"--kubeconfig", e.kubeconfig, "--wait", clusterCreateTimeout.String(), "--config", "-"); err != nil {
		// Half a cluster would count as one that is there on the next
		// run: delete what was made.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, _ = e.run(cleanup, nil, "kind", "delete", "cluster", "--name", e.cluster, "--kubeconfig", e.kubeconfig)
		return err
	}
	return e.writeKubeconfig(ctx)
}

func (e *environment) writeKubeconfig(ctx context.Context) error {
	out, err := e.run(ctx, nil, "kind", "get", "kubeconfig", "--name", e.cluster)
	if err != nil {
		return err
	}
	return writeFileAtomic(e.kubeconfig, out, 0o600)
}

// waitForAPI waits until the cluster's API server answers: after the node
// was started, it takes a few seconds.
func (e *environment) waitForAPI(ctx context.Context) error {
	deadline := time.Now().Add(clusterCreateTimeout)
	for {
		_, err := e.kubectl(ctx, nil, "get", "--raw", "/readyz", "--request-timeout=5s")
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the cluster did not come back within %s: %w", short(clusterCreateTimeout), err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// choosePort settles the port up runs on. A cluster that is there keeps the
// one it was made with. A new one takes --port; without --port and with the
// default in use, the next free one.
func (e *environment) choosePort(ctx context.Context) error {
	exists, err := e.kindClusterExists(ctx)
	if err != nil {
		return err
	}
	if exists {
		port, err := e.nodePort(ctx)
		if err != nil {
			return err
		}
		if e.portSet && port != e.Port {
			e.ui.note("keeping port %d, the one the cluster was made with (--port %d applies to a new cluster)", port, e.Port)
		}
		e.Port = port
		return nil
	}
	if portFree(e.Port) {
		return nil
	}
	if e.portSet {
		return fmt.Errorf("port %d is used by another program: pass another --port between %d and %d, or leave --port out to pick a free one",
			e.Port, nodePortMin, nodePortMax)
	}
	for port := e.Port + 1; port <= nodePortMax; port++ {
		if portFree(port) {
			e.ui.note("port %d is in use, using %d", e.Port, port)
			e.Port = port
			return nil
		}
	}
	return fmt.Errorf("no free port between %d and %d", e.Port, nodePortMax)
}

func portFree(port int) bool {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

// prepull pulls images into the node, a few at a time, while the steps before
// the operator's work go on: the operator needs them one after another, each
// once the one before is ready, and they are the most of the time a first
// run takes. A pull that fails is left to the kubelet, which tries again.
func (e *environment) prepull(ctx context.Context, images []string) {
	const parallel = 4
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for _, image := range images {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			_, _ = e.run(ctx, nil, e.rt, "exec", e.node(), "crictl", "pull", image)
		}()
	}
	wg.Wait()
}

// loadLocalImages loads the images this machine's runtime has under
// --version into the node: all of them in one archive, which kind loads at
// once.
func (e *environment) loadLocalImages(ctx context.Context) error {
	images := e.images()
	archive := filepath.Join(e.state, "images.tar")
	defer func() { _ = os.Remove(archive) }()
	if _, err := e.run(ctx, nil, e.rt, append([]string{"save", "-o", archive}, images...)...); err != nil {
		return fmt.Errorf("%w\nBuild the images first: make local-images VERSION=%s", err, e.Version)
	}
	_, err := e.run(ctx, nil, "kind", "load", "image-archive", "--name", e.cluster, archive)
	return err
}
