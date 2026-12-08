//go:build e2e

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

package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	sdkaddon "github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database/databasetest"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

// The binaries of the quickstart add-on's flavours under test (make e2e
// builds them). Their tests need a Postgres: databasetest.EnvURL
// (RAILGRID_TEST_POSTGRES_URL, `make run-postgres`); without it they are
// skipped, and say so.
const (
	quickstartDatabaseBinaryEnv = "RAILGRID_QUICKSTART_DATABASE_BIN"
	quickstartBackendBinaryEnv  = "RAILGRID_QUICKSTART_BACKEND_BIN"
)

var (
	guestbooksGVR = schema.GroupVersionResource{Group: "guestbook.railgrid.ai", Version: "v1alpha1", Resource: "guestbooks"}
	rotasGVR      = schema.GroupVersionResource{Group: "oncall.railgrid.ai", Version: "v1alpha1", Resource: "rotas"}
)

// flavourAddon is one flavour's add-on, running against the hub with a
// database of its own, and bound in a team workspace of an organization of
// alice's.
type flavourAddon struct {
	addon, scope, teamCluster string
	// database is the add-on's RAILGRID_ADDON_DATABASE_URL: a schema of its
	// own, owned by a role that is not a superuser, so row-level security
	// applies to the add-on.
	database string
}

// runFlavour runs the binary binaryEnv names as an organization's add-on, as
// TestQuickstartAddon runs the quickstart: init as the author, then run as
// the identity init wrote, with a database; and binds it.
func runFlavour(t *testing.T, alice *caller, binaryEnv, displayName string) flavourAddon {
	t.Helper()
	databaseURL := databasetest.URLAs(t, "addon")
	binary, err := filepath.Abs(os.Getenv(binaryEnv))
	if err == nil {
		_, err = os.Stat(binary)
	}
	if os.Getenv(binaryEnv) == "" || err != nil {
		t.Fatalf("no add-on binary in %s (%v): run `make e2e`, or build it and set %s", binaryEnv, err, binaryEnv)
	}
	ctx := t.Context()
	dir := t.TempDir()

	org := createOrganization(t, alice, displayName+"s")
	team, teamCluster := firstWorkspace(t, alice, org)
	request, err := alice.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: displayName},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("asking for an add-on: %v", err)
	}
	addon, addonCluster := request.Name, request.Status.ClusterName
	entry(t, alice, addonCluster, true)

	authorKubeconfig := filepath.Join(dir, "author.kubeconfig")
	serverKubeconfig := filepath.Join(dir, "server.kubeconfig")
	kubeconfig := clientcmdapi.NewConfig()
	kubeconfig.Clusters["addon"] = &clientcmdapi.Cluster{Server: hub.url + "/clusters/" + addonCluster, InsecureSkipTLSVerify: true}
	kubeconfig.AuthInfos["author"] = &clientcmdapi.AuthInfo{Token: alice.token}
	kubeconfig.Contexts["addon"] = &clientcmdapi.Context{Cluster: "addon", AuthInfo: "author"}
	kubeconfig.CurrentContext = "addon"
	if err := clientcmd.WriteToFile(*kubeconfig, authorKubeconfig); err != nil {
		t.Fatal(err)
	}
	ports, err := freePorts(2)
	if err != nil {
		t.Fatal(err)
	}
	server := addonURL(ports[0])
	init := exec.CommandContext(ctx, binary, "init", "--url", server, "--write-kubeconfig", serverKubeconfig)
	init.Env = append(os.Environ(), sdkaddon.EnvKubeconfig+"="+authorKubeconfig)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("%s init: %v\n%s", displayName, err, out)
	}

	logFile, err := os.Create(filepath.Join(dir, "addon.log"))
	if err != nil {
		t.Fatal(err)
	}
	run := exec.Command(binary, "run", "--url", server)
	run.Env = append(os.Environ(),
		sdkaddon.EnvKubeconfig+"="+serverKubeconfig,
		fmt.Sprintf("%s=%d", sdkaddon.EnvPort, ports[0]),
		fmt.Sprintf("RAILGRID_METRICS_LISTEN=127.0.0.1:%d", ports[1]),
		sdkaddon.EnvTLSCertFile+"="+hub.addons.ServingCertFile,
		sdkaddon.EnvTLSKeyFile+"="+hub.addons.ServingKeyFile,
		sdkaddon.EnvKCPClientCAFile+"="+hub.addons.CAFile,
		database.EnvURL+"="+databaseURL,
	)
	run.Stdout, run.Stderr = logFile, logFile
	if err := run.Start(); err != nil {
		t.Fatalf("starting the %s add-on: %v", displayName, err)
	}
	t.Cleanup(func() {
		_ = run.Process.Signal(syscall.SIGTERM)
		_ = run.Wait()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("the end of the %s log:\n%s", displayName, tail(logFile.Name(), 60))
		}
	})

	scope := org + ":" + team
	if _, err := alice.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", addon, nil), metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the add-on: %v", err)
	}
	return flavourAddon{addon: addon, scope: scope, teamCluster: teamCluster, database: databaseURL}
}

// rows counts the rows of table that belong to workspace, read past the
// add-on: as the test's own Postgres user, in the add-on's schema.
func (f flavourAddon) rows(t *testing.T, table, workspace string) int {
	t.Helper()
	u, err := url.Parse(f.database)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := url.Parse(os.Getenv(databasetest.EnvURL))
	if err != nil {
		t.Fatal(err)
	}
	q := admin.Query()
	q.Set("search_path", u.Query().Get("search_path"))
	admin.RawQuery = q.Encode()
	db, err := sql.Open("postgres", admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM `+pq.QuoteIdentifier(table)+` WHERE workspace = $1`, workspace).Scan(&n); err != nil {
		t.Fatalf("counting %s: %v", table, err)
	}
	return n
}

// TestQuickstartDatabaseAddon is the guestbook add-on, the scaffold's
// database flavour, as an organization runs it: a book is an object in
// kcp, its signatures are rows of the add-on's Postgres, written and read
// through verbs on the book, and they go with the book, and with the
// workspace's binding of the add-on.
func TestQuickstartDatabaseAddon(t *testing.T) {
	alice, bob := as(t, "e2e-alice"), as(t, "e2e-bob")
	f := runFlavour(t, alice, quickstartDatabaseBinaryEnv, "Guestbook")
	ctx := t.Context()
	books := alice.cluster(t, f.teamCluster).Resource(guestbooksGVR)

	newBook := func(name string) {
		t.Helper()
		wait(t, "creating the Guestbook "+name, func(ctx context.Context) (bool, error) {
			_, err := books.Create(ctx, object(guestbooksGVR.GroupVersion().String(), "Guestbook", name, map[string]any{"title": "Book " + name}), metav1.CreateOptions{})
			return err == nil || apierrors.IsAlreadyExists(err), err
		})
		wait(t, "the add-on opening "+name, func(ctx context.Context) (bool, error) {
			book, err := books.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			return conditionTrue(book, "Ready") && slices.Contains(book.GetFinalizers(), "guestbook.railgrid.ai/entries"),
				fmt.Errorf("finalizers %v, status %v", book.GetFinalizers(), book.Object["status"])
		})
	}
	newBook("offsite")

	// The sign verb writes a row, as the caller kcp named.
	caller := identity.NewStaticToken(alice.token).RBACIdentity
	team := alice.config("/clusters/" + f.teamCluster)
	for _, message := range []string{"first", "second", "third"} {
		var entry struct{ Author, Message string }
		wait(t, "signing the book", func(ctx context.Context) (bool, error) {
			err := verbcall.Call(ctx, team, guestbooksGVR, "offsite", "sign", map[string]any{"message": message}, &entry)
			return err == nil, err
		})
		if entry.Author != caller || entry.Message != message {
			t.Fatalf("signed %+v, want %q by %s", entry, message, caller)
		}
	}
	if err := verbcall.Call(ctx, bob.config("/clusters/"+f.teamCluster), guestbooksGVR, "offsite", "sign", map[string]any{"message": "hi"}, nil); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("a stranger signing: got %v, want HTTP 403", err)
	}

	// The entries verb reads them back, a GET with its query, through kcp.
	entriesPath := "/clusters/" + f.teamCluster + "/apis/" + guestbooksGVR.Group + "/v1alpha1/guestbooks/offsite/entries"
	code, body, err := endpointRequest(ctx, alice, http.MethodGet, entriesPath+"?limit=2", "")
	var page struct {
		Result struct {
			Entries []struct{ Message string }
			Total   int
			Before  int64
		}
	}
	if err != nil || code != http.StatusOK || json.Unmarshal([]byte(body), &page) != nil {
		t.Fatalf("GET entries: %d %s %v", code, body, err)
	}
	if page.Result.Total != 3 || len(page.Result.Entries) != 2 || page.Result.Entries[0].Message != "third" || page.Result.Before == 0 {
		t.Fatalf("the first page of entries is %+v", page.Result)
	}
	if n := f.rows(t, "entries", f.teamCluster); n != 3 {
		t.Fatalf("the database holds %d entries of the workspace, want 3", n)
	}

	// A closed book takes no more.
	if _, err := books.Patch(ctx, "offsite", types.MergePatchType, []byte(`{"spec":{"closed":true}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := verbcall.Call(ctx, team, guestbooksGVR, "offsite", "sign", map[string]any{"message": "late"}, nil); err == nil || !strings.Contains(err.Error(), "no more signatures") {
		t.Fatalf("signing a closed book: %v", err)
	}

	// The tools read the rows too.
	hubMCP := "/services/mcp/clusters/" + f.teamCluster + "/mcp"
	list := f.addon + "__list_guestbooks"
	wait(t, "the add-on's tools counting the entries", func(ctx context.Context) (bool, error) {
		session, err := mcpConnect(ctx, alice, hubMCP)
		if err != nil {
			return false, err
		}
		defer func() { _ = session.Close() }()
		listed, err := session.CallTool(ctx, &mcp.CallToolParams{Name: list})
		if err != nil {
			return false, err
		}
		return !listed.IsError && strings.Contains(mcpText(listed), `"entries":3`), fmt.Errorf("%s: %s", list, mcpResultText(listed))
	})

	// Deleting the book deletes its rows before the book goes.
	if err := books.Delete(ctx, "offsite", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	wait(t, "the book going, its rows first", func(ctx context.Context) (bool, error) {
		_, err := books.Get(ctx, "offsite", metav1.GetOptions{})
		return apierrors.IsNotFound(err), err
	})
	if n := f.rows(t, "entries", f.teamCluster); n != 0 {
		t.Fatalf("the deleted book left %d rows", n)
	}

	// Unbinding the add-on deletes the workspace's books, each after its
	// rows: nothing of the workspace is left in the database.
	newBook("party")
	if err := verbcall.Call(ctx, team, guestbooksGVR, "party", "sign", map[string]any{"message": "bye"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := alice.addonBindings(t, f.scope).Delete(ctx, f.addon, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("unbinding the add-on: %v", err)
	}
	wait(t, "the unbound workspace's rows going", func(context.Context) (bool, error) {
		n := f.rows(t, "entries", f.teamCluster)
		return n == 0, fmt.Errorf("%d rows of the workspace are left", n)
	})
}

// TestQuickstartBackendAddon is the oncall add-on, the scaffold's backend
// flavour: a Rota is an object in kcp, its reconciler plans its shifts into
// the add-on's Postgres and says so in its status, and the add-on's backend
// endpoints and tools answer questions across every Rota from those rows,
// through kcp.
func TestQuickstartBackendAddon(t *testing.T) {
	alice, bob := as(t, "e2e-alice"), as(t, "e2e-bob")
	f := runFlavour(t, alice, quickstartBackendBinaryEnv, "On call")
	ctx := t.Context()
	rotas := alice.cluster(t, f.teamCluster).Resource(rotasGVR)

	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second).Format(time.RFC3339)
	spec := map[string]any{"members": []any{map[string]any{"name": "ada"}, map[string]any{"name": "grace"}}, "start": start, "shiftHours": int64(24), "weeks": int64(1)}
	wait(t, "creating a Rota", func(ctx context.Context) (bool, error) {
		_, err := rotas.Create(ctx, object(rotasGVR.GroupVersion().String(), "Rota", "platform", spec), metav1.CreateOptions{})
		return err == nil || apierrors.IsAlreadyExists(err), err
	})
	planned := func(generation int64) {
		t.Helper()
		wait(t, "the add-on planning the Rota", func(ctx context.Context) (bool, error) {
			rota, err := rotas.Get(ctx, "platform", metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			shifts, _, _ := unstructured.NestedInt64(rota.Object, "status", "shifts")
			observed, _, _ := unstructured.NestedInt64(rota.Object, "status", "observedGeneration")
			return conditionTrue(rota, "Ready") && shifts == 7 && observed >= generation, fmt.Errorf("status %v", rota.Object["status"])
		})
	}
	planned(1)
	if n := f.rows(t, "shifts", f.teamCluster); n != 7 {
		t.Fatalf("the database holds %d shifts of the workspace, want 7", n)
	}

	api := "/clusters/" + f.teamCluster + "/apis/" + rotasGVR.Group + "/v1alpha1"
	type shift struct{ Rota, Person string }
	ask := func(who *caller, path string) (int, []shift) {
		t.Helper()
		code, body, err := endpointRequest(ctx, who, http.MethodGet, api+path, "")
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		var out struct {
			Result struct{ Shifts, OnCall []shift }
		}
		if code == http.StatusOK {
			if err := json.Unmarshal([]byte(body), &out); err != nil {
				t.Fatalf("GET %s: %s", path, body)
			}
		}
		return code, append(out.Result.Shifts, out.Result.OnCall...)
	}

	// The endpoints, through kcp: a collection with its query, one object.
	wait(t, "the backend answering", func(context.Context) (bool, error) {
		code, shifts := ask(alice, "/shifts?rota=platform")
		return code == http.StatusOK && len(shifts) == 7, fmt.Errorf("%d %v", code, shifts)
	})
	if code, shifts := ask(alice, "/shifts?person=grace"); code != http.StatusOK || len(shifts) != 3 {
		t.Fatalf("grace's shifts: %d %v", code, shifts)
	}
	if code, now := ask(alice, "/on-call"); code != http.StatusOK || len(now) != 1 || now[0].Person != "ada" || now[0].Rota != "platform" {
		t.Fatalf("on call now: %d %v", code, now)
	}
	if code, now := ask(alice, "/on-call/platform"); code != http.StatusOK || len(now) != 1 || now[0].Person != "ada" {
		t.Fatalf("on call on platform: %d %v", code, now)
	}
	if code, now := ask(alice, "/on-call/nowhere"); code != http.StatusForbidden && (code != http.StatusOK || len(now) != 0) {
		t.Fatalf("on call on a Rota that is not there: %d %v", code, now)
	}
	if code, _ := ask(alice, "/shifts?from=yesterday"); code != http.StatusBadRequest {
		t.Fatalf("a window that is no time: %d, want 400", code)
	}
	// What the backend does not serve, and who it does not serve.
	if code, _, err := endpointRequest(ctx, alice, http.MethodPost, api+"/shifts", `{"input":{}}`); err != nil || code != http.StatusMethodNotAllowed {
		t.Fatalf("POST shifts: %d %v, want 405 from the add-on", code, err)
	}
	if code, _ := ask(bob, "/on-call"); code != http.StatusForbidden {
		t.Fatalf("a stranger asking who is on call: %d, want 403", code)
	}
	if code, _ := ask(alice, "/on-call/platform/next"); code != http.StatusForbidden {
		t.Fatalf("below one object of an endpoint: %d, want kcp's 403", code)
	}

	// The tools ask the same backend.
	hubMCP := "/services/mcp/clusters/" + f.teamCluster + "/mcp"
	who := f.addon + "__who_is_on_call"
	wait(t, "the add-on's tools saying who is on call", func(ctx context.Context) (bool, error) {
		session, err := mcpConnect(ctx, alice, hubMCP)
		if err != nil {
			return false, err
		}
		defer func() { _ = session.Close() }()
		answer, err := session.CallTool(ctx, &mcp.CallToolParams{Name: who})
		if err != nil {
			return false, err
		}
		return !answer.IsError && strings.Contains(mcpText(answer), `"person":"ada"`), fmt.Errorf("%s: %s", who, mcpResultText(answer))
	})

	// A new spec is a new plan: the reconciler replaces the rows.
	if _, err := rotas.Patch(ctx, "platform", types.MergePatchType, []byte(`{"spec":{"members":[{"name":"linus"}]}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	planned(2)
	wait(t, "the backend answering from the new plan", func(context.Context) (bool, error) {
		code, now := ask(alice, "/on-call/platform")
		return code == http.StatusOK && len(now) == 1 && now[0].Person == "linus", fmt.Errorf("%d %v", code, now)
	})

	// Deleting the Rota deletes its rows before it goes.
	if err := rotas.Delete(ctx, "platform", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	wait(t, "the Rota going, its rows first", func(ctx context.Context) (bool, error) {
		_, err := rotas.Get(ctx, "platform", metav1.GetOptions{})
		return apierrors.IsNotFound(err), err
	})
	if n := f.rows(t, "shifts", f.teamCluster); n != 0 {
		t.Fatalf("the deleted Rota left %d rows", n)
	}
}
