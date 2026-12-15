// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package catalog is what the operator knows about each first-party add-on:
// its image, its listeners, the add-ons it builds on, and every flag and
// environment variable its `init` and `serve` take. The PlatformAddon
// controller builds an add-on's init Job, Deployment and Service from an
// Entry and plain inputs (render.go), and orders add-ons with Order.
//
// The entries are written from the add-ons' own init.go and serve.go and the
// packages those call; catalog_test.go checks every variable named here
// against that source, so a renamed variable fails a test instead of an
// install. What an add-on requires is not written here at all: it is read
// from the Addon manifest the add-on ships (manifests.go).
//
// The package depends on no other part of the operator. Its inputs are plain
// structs and its outputs k8s.io/api/core/v1 types.
package catalog

import (
	"fmt"
	"slices"
	"strings"
)

// Level says how much an add-on needs a setting.
type Level string

const (
	// Required: the add-on does not start, or does nothing useful, without it.
	Required Level = "Required"
	// Recommended: the add-on runs without it, in a way no installation
	// should be left in (state kept in memory, files in a temporary
	// directory, a feature every tenant sees switched off).
	Recommended Level = "Recommended"
	// Optional: a default that suits most installations.
	Optional Level = "Optional"
)

// Source says who gives a setting its value.
type Source string

const (
	// FromOperator: the builders of this package set it from their inputs.
	FromOperator Source = "Operator"
	// FromConfig: a key of PlatformAddon.spec.config maps to it (Entry.Config).
	FromConfig Source = "Config"
	// FromUser: nothing here sets it. It reaches the add-on only when the
	// user passes it, in spec.env or from a Secret of their own.
	FromUser Source = "User"
)

// Setting is one environment variable an add-on reads.
type Setting struct {
	// Name is the variable.
	Name string
	// Init and Serve say which subcommand reads it.
	Init, Serve bool
	Level       Level
	Source      Source
	// Flag, when set, is the flag the builders pass instead of the variable.
	Flag string
	// Secret marks a value that belongs in a Secret, not in a pod spec.
	Secret bool
	// Default is what the add-on uses when the variable is unset.
	Default string
	// Description says what the value is, and what its absence means.
	Description string
}

// Scope says who must be able to reach a listener.
type Scope string

const (
	// ScopeCluster: kcp and nothing else, over the add-on's Service.
	ScopeCluster Scope = "Cluster"
	// ScopePublic: the internet. Whoever installs the add-on routes a public
	// address to it (a Gateway route), and tells the add-on that address.
	ScopePublic Scope = "Public"
	// ScopePods: the add-on's other replicas, by pod IP. It belongs on the
	// container and in no Service.
	ScopePods Scope = "Pods"
)

// Listener is a port an add-on listens on besides its serving port.
type Listener struct {
	// Name is the port's name, on the container and the Service.
	Name string
	Port int32
	// Env is the variable that says where to listen. AddrEnv says whether it
	// takes an address (":8093") or a bare port ("8090").
	Env     string
	AddrEnv bool
	Scope   Scope
	// URLEnv, on a public listener, is the variable that tells the add-on
	// the address the listener is reached at from outside.
	URLEnv string
	// Paths are what a public route must carry to the listener.
	Paths []string
	// Description says what the listener is for.
	Description string
}

// Database is an add-on's Postgres database.
type Database struct {
	// Env is the variable holding the postgres:// URL. Every add-on reads a
	// different one.
	Env string
	// Level is Recommended for every add-on that has one: without the URL
	// the add-on keeps the same state in memory and forgets it on restart.
	Level Level
	// Description says what is kept there.
	Description string
}

// DataDir is a directory an add-on keeps files in. Unset, each defaults to a
// directory under the system's temporary one.
type DataDir struct {
	// Env is the variable naming the directory.
	Env string
	// Subdir is the directory's place inside the add-on's data volume.
	Subdir string
	// Durable says the files must outlive the pod: they are what a tenant
	// made and nothing else has a copy. Such a directory belongs on a volume
	// claim. One that is not durable holds what is in flight or can be made
	// again, and a pod's own scratch space will do.
	Durable bool
	// Shared says every replica must see the same files, and nothing but a
	// volume holds them: the add-on has no object store for them. Each
	// replica serves from its own copy of what another one wrote otherwise.
	// An add-on with such a directory runs more than one replica, or in the
	// hub, only on a ReadWriteMany volume. Shared implies Durable.
	Shared bool
	// Description says what is kept there.
	Description string
}

// EnvCondition is something the rendered environment must say.
type EnvCondition struct {
	// Name is the variable. Value is what it must be; empty means set to
	// anything.
	Name, Value string
	// Reason says why, for the error.
	Reason string
}

// Replicas says whether an add-on may run more than one replica. Every
// add-on runs its reconcilers under a leader lease in its own workspace, so
// this is about what else it keeps on one replica.
type Replicas struct {
	// Max is the most replicas the add-on runs correctly with; 0 is no limit.
	Max int32
	// Needs is what more than one replica needs of the environment.
	Needs []EnvCondition
	// Description says what decides it.
	Description string
}

// Entry is everything the operator knows about one add-on.
type Entry struct {
	// Name is the add-on's name: its Addon's, its workspace's and its
	// PlatformAddon's.
	Name string
	// Component is the image's name, <registry>/<Component>:<version>. The
	// image's entrypoint is the add-on's binary, so a container's args are
	// the subcommand and its flags.
	Component string
	// Port is the serving port: where kcp forwards the add-on's verbs, and
	// where /healthz, /livez and /readyz answer. Plain HTTP unless the
	// add-on is given a certificate.
	Port int32
	// Listeners are the add-on's other ports. The metrics listener, which
	// every add-on has, is MetricsPort.
	Listeners []Listener
	// Requires names the add-ons this one builds on, as its embedded Addon
	// manifest declares them: their init runs before its own, and their
	// servers before its server.
	Requires []string
	// OptionalRequires names add-ons that this one enhances when present:
	// ordered before this add-on when installed together, without requiring
	// them to be installed.
	OptionalRequires []string
	// Database is the add-on's database, nil when it has none.
	Database *Database
	// RuntimeCluster says the add-on runs workloads on a kro runtime
	// cluster (RuntimeInput).
	RuntimeCluster bool
	// DataDirs are the directories the add-on keeps files in.
	DataDirs []DataDir
	Replicas Replicas
	// Settings is every variable init and serve read.
	Settings []Setting
	// Config maps the keys of PlatformAddon.spec.config to variables.
	Config []ConfigKey
	// SDK says the add-on is built on the add-on SDK
	// (pkg/addons/sdk/addon), which reads its kubeconfig, certificate and
	// database under fixed names (the SDK* variables) instead of names of
	// the add-on's own.
	SDK bool
}

const (
	// ReadinessPath, LivenessPath and HealthPath answer on an add-on's
	// serving port without a credential. Ready means the add-on is watching
	// every workspace that bound its export.
	ReadinessPath = "/readyz"
	LivenessPath  = "/livez"
	HealthPath    = "/healthz"

	// ServingPortName names the serving port on the container and Service.
	ServingPortName = "http"

	// MetricsPort is where every add-on serves Prometheus metrics, on
	// MetricsPath, unless MetricsEnv says otherwise. Plain HTTP, never the
	// serving port.
	MetricsPort     int32 = 9090
	MetricsPortName       = "metrics"
	MetricsPath           = "/metrics"
	MetricsEnv            = "RAILGRID_METRICS_LISTEN"

	// ServeKubeconfigEnv names the file holding the kubeconfig the server
	// runs with, which init wrote. InitKubeconfigEnv names the one init
	// installs the add-on with: kcp's admin, addressed at the add-on's
	// workspace (Entry.Workspace).
	ServeKubeconfigEnv = "RAILGRID_PROVIDER_KUBECONFIG"
	InitKubeconfigEnv  = "KUBECONFIG"

	// PortEnv sets the serving port.
	PortEnv = "PORT"

	// ExternalURLEnv is kcp's public address, for the add-ons that hand it
	// to something outside the cluster (edges, agents).
	ExternalURLEnv = "RAILGRID_HUB_EXTERNAL_URL"

	// ConsoleURLEnv is the console's public address, the hub's, for the
	// add-ons whose pages a browser is sent back to (code).
	ConsoleURLEnv = "RAILGRID_CONSOLE_URL"

	// ActionsExternalURLEnv is the same address under the name the agents
	// add-on reads it by: where an application it generated, running on a
	// runtime cluster, reaches kcp to call its actions.
	ActionsExternalURLEnv = "RAILGRID_ACTIONS_EXTERNAL_URL"

	// ExternalCAFileEnv names a file with the CA bundle kcp's public
	// address is verified with, for the add-on that hands it on (edges).
	ExternalCAFileEnv = "RAILGRID_HUB_CA_FILE"

	// DefaultCustomPort and DefaultCustomDatabaseEnv are what Custom gives
	// an add-on that names no port and no database variable: the API's
	// defaults of PlatformAddon.spec.custom.
	DefaultCustomPort        int32 = 8080
	DefaultCustomDatabaseEnv       = SDKDatabaseEnv

	// SDKKubeconfigEnv, SDKTLSCertEnv, SDKTLSKeyEnv, SDKKCPClientCAEnv and
	// SDKDatabaseEnv are the variables an add-on built on the SDK reads
	// (Entry.SDK): pkg/addons/sdk/addon's EnvKubeconfig, EnvTLSCertFile,
	// EnvTLSKeyFile and EnvKCPClientCAFile, and pkg/addons/sdk/database's
	// EnvURL.
	SDKKubeconfigEnv  = "RAILGRID_ADDON_KUBECONFIG"
	SDKTLSCertEnv     = "RAILGRID_ADDON_TLS_CERT_FILE"
	SDKTLSKeyEnv      = "RAILGRID_ADDON_TLS_KEY_FILE"
	SDKKCPClientCAEnv = "RAILGRID_ADDON_KCP_CLIENT_CA_FILE"
	SDKDatabaseEnv    = "RAILGRID_ADDON_DATABASE_URL"

	// KubeconfigSecretKey is the key `init --write-kubeconfig-secret` writes
	// the server's kubeconfig under.
	KubeconfigSecretKey = "kubeconfig"

	// workspaceParent is where the hub keeps the workspace of every core
	// add-on (--core-addons).
	workspaceParent = "root:railgrid:system:addons"
)

// Workspace is the kcp workspace the add-on is installed in. The kubeconfig
// init runs with must address it: its server ends in /clusters/<Workspace>.
func (e Entry) Workspace() string {
	return workspaceParent + ":" + e.Name
}

// envPrefix is the add-on's name as its own variables spell it.
func (e Entry) envPrefix() string {
	return strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(e.Name))
}

// URLEnv is the variable form of init's --url.
func (e Entry) URLEnv() string {
	return "RAILGRID_" + e.envPrefix() + "_URL"
}

// KubeconfigEnv names the file holding the kubeconfig the server runs
// with: ServeKubeconfigEnv, or SDKKubeconfigEnv for an add-on built on the
// SDK.
func (e Entry) KubeconfigEnv() string {
	if e.SDK {
		return SDKKubeconfigEnv
	}
	return ServeKubeconfigEnv
}

// TLSCertEnv and TLSKeyEnv name the certificate the serving port serves TLS
// with. Both set, the port is HTTPS and so is the URL init registers.
func (e Entry) TLSCertEnv() string {
	if e.SDK {
		return SDKTLSCertEnv
	}
	return "RAILGRID_" + e.envPrefix() + "_TLS_CERT_FILE"
}

func (e Entry) TLSKeyEnv() string {
	if e.SDK {
		return SDKTLSKeyEnv
	}
	return "RAILGRID_" + e.envPrefix() + "_TLS_KEY_FILE"
}

// KCPClientCAEnv names the CA of the client certificate kcp presents when it
// forwards a request to the serving port (the hub's
// --kcp-addon-client-cert-file).
func (e Entry) KCPClientCAEnv() string {
	if e.SDK {
		return SDKKCPClientCAEnv
	}
	return "RAILGRID_" + e.envPrefix() + "_KCP_CLIENT_CA_FILE"
}

// Setting is the entry's setting of that name.
func (e Entry) Setting(name string) (Setting, bool) {
	for _, s := range e.Settings {
		if s.Name == name {
			return s, true
		}
	}
	return Setting{}, false
}

// SecretSettings names the variables whose values belong in a Secret.
func (e Entry) SecretSettings() []string {
	var names []string
	for _, s := range e.Settings {
		if s.Secret {
			names = append(names, s.Name)
		}
	}
	return names
}

// PublicListener is the listener that must be reachable from the internet,
// if the add-on has one.
func (e Entry) PublicListener() (Listener, bool) {
	for _, l := range e.Listeners {
		if l.Scope == ScopePublic {
			return l, true
		}
	}
	return Listener{}, false
}

// UsesExternalCA says whether the add-on reads the CA bundle of kcp's public
// address (ServeInput.ExternalCAFile): whether there is a point in mounting
// one into its pod.
func (e Entry) UsesExternalCA() bool {
	_, reads := e.Setting(ExternalCAFileEnv)
	return reads
}

// DurableDataDirs says whether any of the add-on's directories must outlive
// its pod, and so whether the add-on needs a volume claim.
func (e Entry) DurableDataDirs() bool {
	return slices.ContainsFunc(e.DataDirs, func(d DataDir) bool { return d.Durable })
}

// SharedDataDir is the first of the add-on's directories that every replica
// must share on one volume, and whether there is one.
func (e Entry) SharedDataDir() (DataDir, bool) {
	i := slices.IndexFunc(e.DataDirs, func(d DataDir) bool { return d.Shared })
	if i < 0 {
		return DataDir{}, false
	}
	return e.DataDirs[i], true
}

// CustomInput describes an add-on the catalog does not know
// (PlatformAddon.spec.custom).
type CustomInput struct {
	// Port is the serving port; 0 is DefaultCustomPort.
	Port int32
	// Database says the add-on has a Postgres database. DatabaseEnv is the
	// variable its URL is passed in; empty is DefaultCustomDatabaseEnv.
	Database    bool
	DatabaseEnv string
	// Requires names the add-ons this one builds on.
	Requires []string
}

// Custom is the entry of an add-on outside the catalog. Such an add-on is
// built on the add-on SDK (Entry.SDK) and has the contract of a first-party
// one (init with --url and --write-kubeconfig-secret, serve on one port
// with /readyz and /livez) and
// none of the catalog's knowledge of it, so it gets what every add-on gets:
// its kubeconfig, its serving port, kcp's public address, the probes and the
// metrics port, the add-ons it says it requires and, when it has one, its
// database. It has no config keys, no other listeners and no data
// directories; everything else it reads is the user's to pass in spec.env.
func Custom(name string, in CustomInput) Entry {
	e := Entry{Name: name, Component: name, Port: in.Port, Requires: slices.Clone(in.Requires), SDK: true}
	if e.Port == 0 {
		e.Port = DefaultCustomPort
	}
	e.Replicas.Description = "unknown to the operator: whether more than one replica is safe is the add-on's own business."
	e.Settings = append(commonSettings(e), Setting{
		Name: ExternalURLEnv, Serve: true, Level: Optional, Source: FromOperator,
		Description: "kcp's public address.",
	})
	if in.Database {
		env := in.DatabaseEnv
		if env == "" {
			env = DefaultCustomDatabaseEnv
		}
		e.Database = &Database{Env: env, Level: Recommended, Description: "the add-on's own"}
		e.Settings = append(e.Settings, Setting{
			Name: env, Serve: true, Level: Recommended, Source: FromOperator, Secret: true,
			Description: "Postgres URL of the add-on's database.",
		})
	}
	return e
}

// Get is the entry of the add-on called name.
func Get(name string) (Entry, bool) {
	for _, e := range entries {
		if e.Name == name {
			return e.clone(), true
		}
	}
	return Entry{}, false
}

// Names are the add-ons the catalog knows, in an order in which each comes
// after the ones it requires.
func Names() []string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	return names
}

// clone is a copy the caller may change without changing the catalog.
func (e Entry) clone() Entry {
	e.Listeners = slices.Clone(e.Listeners)
	e.Requires = slices.Clone(e.Requires)
	e.OptionalRequires = slices.Clone(e.OptionalRequires)
	e.DataDirs = slices.Clone(e.DataDirs)
	e.Settings = slices.Clone(e.Settings)
	e.Config = slices.Clone(e.Config)
	e.Replicas.Needs = slices.Clone(e.Replicas.Needs)
	if e.Database != nil {
		database := *e.Database
		e.Database = &database
	}
	return e
}

// entries is the catalog, with what each add-on requires read from its
// manifest. A manifest that does not parse, or is another add-on's, is a
// defect of the build, which the package's tests catch: it panics here.
var entries = load()

func load() []Entry {
	out := definitions()
	for i := range out {
		requires, optional, err := manifestRequires(out[i].Name)
		if err != nil {
			panic(fmt.Sprintf("operator catalog: %v", err))
		}
		out[i].Requires = requires
		out[i].OptionalRequires = optional
		out[i].Settings = append(commonSettings(out[i]), out[i].Settings...)
	}
	return out
}
