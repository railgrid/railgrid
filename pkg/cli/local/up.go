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
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// up makes or updates the local railgrid and waits until it is Ready. The
// package's doc says what each step does and why in this order.
func (e *environment) up(ctx context.Context) error {
	unlock, err := e.lock()
	if err != nil {
		return err
	}
	defer unlock()
	closeLog := e.openLog()
	defer closeLog()

	if previous, err := readSettings(e.state); err == nil && previous.Version != "" && previous.Version != e.Version {
		e.ui.printf("Updating your local Railgrid from %s to %s.\n\n", previous.Version, e.Version)
	}
	e.ui.steps = 5
	if e.timeout <= 0 {
		e.ui.steps = 4
	}

	var exists bool
	if err := e.ui.step("Checking this computer", func() error {
		warnings, err := e.preflight(ctx, "kind", "kubectl", "helm")
		if err != nil {
			return err
		}
		for _, w := range warnings {
			e.ui.warn(w)
		}
		if exists, err = e.kindClusterExists(ctx); err != nil {
			return err
		}
		_, err = ensureCA(e.caDir)
		return err
	}); err != nil {
		return err
	}
	e.offerTrust(ctx)

	title := "Starting the local cluster"
	if !exists {
		title = "Creating the local cluster (the first time takes 10 to 15 minutes in all)"
	}
	if err := e.ui.step(title, func() error {
		if err := os.MkdirAll(e.state, 0o700); err != nil {
			return err
		}
		if err := e.choosePort(ctx); err != nil {
			return err
		}
		if err := e.ensureCluster(ctx); err != nil {
			return fmt.Errorf("making the kind cluster %s: %w", e.cluster, err)
		}
		if err := e.waitForAPI(ctx); err != nil {
			return err
		}
		return writeSettings(e.state, e.settings)
	}); err != nil {
		return err
	}

	// The images are pulled while everything else goes on, until the
	// operator is done with them.
	// up waits for the pulls to stop before it returns: they write to
	// up.log, which closes then.
	pullCtx, stopPulling := context.WithCancel(ctx)
	pulled := make(chan struct{})
	go func() {
		defer close(pulled)
		e.prepull(pullCtx, e.prepullImages())
	}()
	defer func() {
		stopPulling()
		<-pulled
	}()

	if err := e.ui.step("Installing the gateway and the Railgrid operator", func() error {
		if err := e.installGatewayAPI(ctx); err != nil {
			return err
		}
		g, gctx := errgroup.WithContext(ctx)
		g.Go(func() error { return e.ensureGateway(gctx) })
		g.Go(func() error {
			if e.loadImages {
				if err := e.loadLocalImages(gctx); err != nil {
					return err
				}
			}
			return e.installOperator(gctx)
		})
		return g.Wait()
	}); err != nil {
		return err
	}

	if err := e.ui.step("Applying Railgrid with "+e.addonList(), func() error {
		if e.needsStudioTools() {
			if err := e.apply(ctx, []byte(studioManifests())); err != nil {
				return fmt.Errorf("applying the Studio's search and browser: %w", err)
			}
		}
		manifests, err := e.platformManifests()
		if err != nil {
			return err
		}
		if err := e.apply(ctx, manifests); err != nil {
			return fmt.Errorf("applying the Platform: %w", err)
		}
		return e.pruneAddons(ctx)
	}); err != nil {
		return err
	}

	if e.timeout <= 0 {
		e.printAccess("Railgrid is starting: `railgrid local status` shows how far it is.", false)
		if e.timings {
			e.ui.writeTimings()
		}
		return nil
	}
	start := time.Now()
	if err := e.waitReady(ctx, "Starting Railgrid"); err != nil {
		return err
	}
	e.finish(ctx, time.Since(start))
	return nil
}

func (e *environment) addonList() string {
	if len(e.Addons) == 0 {
		return "no add-ons"
	}
	return "add-ons " + strings.Join(e.Addons, ", ")
}

// offerTrust asks to add the local CA to this computer's trust stores while
// it is not in them: with --yes without asking, and without a terminal to ask
// on not at all (the finish says how).
func (e *environment) offerTrust(ctx context.Context) {
	if caTrusted(e.caDir) {
		return
	}
	question := "Let this computer's browsers trust your local Railgrid? It is needed once, and " + passwordPrompt(runtime.GOOS)
	if !e.yes && (!e.ui.interactive || !e.ui.confirm(question, true)) {
		return
	}
	if err := e.trust(ctx); err != nil {
		e.ui.warn(fmt.Sprintf("%v\nRailgrid starts anyway: run `railgrid local trust` to try again.", err))
	}
	e.ui.printf("\n")
}

// passwordPrompt says what the system asks when the CA is trusted.
func passwordPrompt(goos string) string {
	switch goos {
	case "darwin":
		return "macOS will ask for your password."
	case "windows":
		return "Windows will ask you to confirm."
	}
	return "it may ask for your password (sudo)."
}

// waitReady waits until the Platform, the runtime cluster and the add-ons
// are Ready, showing how far each is, as the last step, called title. The
// operator is not given up on for what it reports on the way: an init Job
// that failed is run again, and only the time decides. When it runs out,
// what is still waited for is written with the operator's reason for each.
func (e *environment) waitReady(ctx context.Context, title string) error {
	e.ui.n++
	header := fmt.Sprintf("  [%d/%d] %s", e.ui.n, e.ui.steps, title)
	start := time.Now()
	p := newProgress(e.ui.out, header, e.timeout)
	probe := e.consoleProbe()
	rs := append(rows(nil, e.Addons, e.needsRuntimeCluster()), row{name: consoleRowName, state: statePending})
	for {
		// A read that fails (the API server restarting) keeps what was
		// read last on the screen, and is retried.
		objects, err := e.objects(ctx)
		if err == nil {
			// The conditions can be the ones of before a stop, which
			// the operator has not looked at again yet: the console
			// answering is what says Railgrid is back.
			rs = append(rows(objects, e.Addons, e.needsRuntimeCluster()), probe(ctx))
		}
		p.show(time.Since(start), rs)
		if err == nil && allReady(rs) {
			e.ui.timings = append(e.ui.timings, p.timings()...)
			return nil
		}
		if time.Since(start) >= e.timeout {
			writeNotReady(e.ui.out, e.timeout, rs, e.kubeconfigHint())
			return fmt.Errorf("railgrid did not finish starting within %s (still starting: %s)", short(e.timeout), rowNames(notReady(rs)))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// consoleRowName is the row of the console answering through the Gateway.
const consoleRowName = "console"

// consoleProbe makes the console's row: ready once the console answers at
// its public URL, through the Gateway, with the local CA's certificate. It
// dials 127.0.0.1 itself, so that a computer that cannot resolve the public
// name (dnsWarning) still sees Railgrid start.
func (e *environment) consoleProbe() func(context.Context) row {
	roots := x509.NewCertPool()
	if ca, _, err := loadCA(e.caDir); err == nil && ca != nil {
		roots.AddCert(ca)
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(e.Port))
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, address)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return func(ctx context.Context) row {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.url()+"/", nil)
		if err != nil {
			return row{name: consoleRowName, state: stateWaiting, detail: err.Error()}
		}
		resp, err := client.Do(req)
		if err != nil {
			return row{name: consoleRowName, state: stateWaiting, detail: "NotAnswering: the Gateway does not answer yet"}
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= http.StatusInternalServerError {
			return row{name: consoleRowName, state: stateWaiting, detail: fmt.Sprintf("Starting: answers %s", resp.Status)}
		}
		return row{name: consoleRowName, state: stateReady}
	}
}

// objects reads the Platform, its runtime cluster and its add-ons.
func (e *environment) objects(ctx context.Context) ([]object, error) {
	out, err := e.kubectl(ctx, nil, "-n", platformNamespace, "get", "--request-timeout="+requestTimeout.String(),
		"platforms.operator.railgrid.ai,runtimeclusters.operator.railgrid.ai,platformaddons.operator.railgrid.ai", "-o", "json")
	if err != nil {
		return nil, err
	}
	return parseObjects(out)
}

// finish says Railgrid is ready, where it is, and opens it in the browser.
func (e *environment) finish(ctx context.Context, took time.Duration) {
	trusted := certificateTrusted(e.caDir, e.gatewayCertDir(), e.host)
	opened := false
	if trusted && !e.noOpen && e.ui.tty {
		opened = openBrowser(ctx, runtime.GOOS, e.consoleURL())
	}
	e.printAccess(fmt.Sprintf("Railgrid is ready (took %s).", short(took)), opened)
	if e.timings {
		e.ui.writeTimings()
	}
}

func (e *environment) consoleURL() string {
	// The console's own address is the part before /login: this one starts
	// the sign-in without the page that asks for a click.
	return e.url() + "/login?switch=1"
}

// printAccess writes, under a line that says how Railgrid is, where it is
// and how to sign in to it.
func (e *environment) printAccess(state string, opened bool) {
	_, _ = fmt.Fprintf(e.ui.out, "\n%s\n\n", state)
	writeAccess(e.ui.out, access{
		console:    e.consoleURL(),
		api:        e.apiURL(),
		kubeconfig: e.kubeconfigHint(),
		cluster:    e.cluster,
		trusted:    certificateTrusted(e.caDir, e.gatewayCertDir(), e.host),
		opened:     opened,
	})
}

// kubeconfigHint is the command that points kubectl at the cluster, in this
// system's shell.
func (e *environment) kubeconfigHint() string {
	return kubeconfigCommand(runtime.GOOS, e.kubeconfig)
}

func kubeconfigCommand(goos, path string) string {
	if goos == "windows" {
		return `$env:KUBECONFIG = "` + path + `"`
	}
	if strings.ContainsAny(path, " '\"$") {
		return "export KUBECONFIG='" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	}
	return "export KUBECONFIG=" + path
}

// openLog sends everything the commands run and write to up.log, which a
// failure points at.
func (e *environment) openLog() func() {
	f, err := os.Create(filepath.Join(e.state, logFile))
	if err != nil {
		return func() {}
	}
	_, _ = fmt.Fprintf(f, "railgrid local up, %s, %s\n\n", e.Version, time.Now().Format(time.RFC3339))
	e.setLog(f)
	return func() {
		e.setLog(nil)
		_ = f.Close()
	}
}

// failed is what a command says when it fails: what failed, that running it
// again is safe, and where the whole story is.
func (e *environment) failed(ctx context.Context, err error, again string) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return fmt.Errorf("stopped. Nothing is lost: run `%s` to continue", again)
	}
	hint := fmt.Sprintf("%v\n\nRunning `%s` again is safe: it continues where this run stopped.\nTo start over instead: `railgrid local down%s`.", err, again, nameArg(e.cluster))
	if _, statErr := os.Stat(filepath.Join(e.state, logFile)); statErr == nil {
		hint += "\nEverything it ran is in " + filepath.Join(e.state, logFile) + "."
	}
	return errors.New(hint)
}
