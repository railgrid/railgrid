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

package install

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

// reachableTimeout is how long init waits for kcp to answer at all before
// giving up with the last dial error.
const reachableTimeout = 2 * time.Minute

// waitReachable blocks until the server config addresses answers a request,
// or ctx ends, or reachableTimeout passes. Only dial errors are waited out:
// a connection refused, a reset, a timeout, no route. Any answer, an
// authorization error included, means the server is there and the rest of
// init proceeds and reports what it finds.
//
// Init runs as a Job, a fresh pod every attempt, and dials kcp within a
// second of starting. A NetworkPolicy enforcer that learns a new pod's
// address a few seconds late (k3s's kube-router rejects until it has)
// refuses that first dial, and the Job's next attempt is another fresh pod
// with the same first second. Waiting here turns that into a short delay.
func waitReachable(ctx context.Context, config *rest.Config) error {
	client, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		return fmt.Errorf("discovery client: %w", err)
	}
	log := klog.FromContext(ctx)
	var last error
	backoff := wait.Backoff{Duration: time.Second, Factor: 1.5, Jitter: 0.2, Steps: 20, Cap: 15 * time.Second}
	deadline := time.Now().Add(reachableTimeout)
	for {
		_, err := client.ServerVersion()
		if err == nil || !isDialError(err) {
			return nil
		}
		last = err
		if time.Now().After(deadline) {
			return fmt.Errorf("kcp at %s did not answer for %s: %w", config.Host, reachableTimeout, last)
		}
		log.Info("kcp is not answering yet; waiting", "host", config.Host, "err", err.Error())
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for kcp at %s: %w (last: %v)", config.Host, ctx.Err(), last)
		case <-time.After(backoff.Step()):
		}
	}
}

// isDialError says whether err is about reaching the server rather than
// what the server said: the connection was refused or reset, the dial
// timed out, the address did not resolve. An HTTP status of any kind is
// not a dial error.
func isDialError(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Timeout() || urlErr.Temporary()
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
