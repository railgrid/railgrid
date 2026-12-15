// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package catalog

import (
	"fmt"
	"path"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// InitInput is what the init Job of one add-on is built from.
type InitInput struct {
	// AdminKubeconfigPath is the mounted kubeconfig init installs the
	// add-on with: kcp's admin, its server ending in
	// /clusters/<Entry.Workspace>. The server's kubeconfig init writes
	// names the same server, so it is the address the server's pod will
	// reach kcp at.
	AdminKubeconfigPath string
	// URL is where kcp reaches the add-on's server: its Service, on
	// Entry.Port, https when the server is given a certificate, or the
	// address PlatformAddon.spec.url gives it for a kcp outside the cluster.
	URL string
	// WriteKubeconfigSecret names the Secret init leaves the server's
	// kubeconfig in, "<name>" or "<namespace>/<name>", under
	// KubeconfigSecretKey. The Secret has to exist: init writes that one key
	// with the Job pod's own service account, which needs get and update on
	// the Secret and nothing else.
	WriteKubeconfigSecret string
	// WriteKubeconfigFile is a path init writes the same kubeconfig to. A
	// Job's files end with its pod; this is for a volume that outlives it.
	WriteKubeconfigFile string
	// Config is PlatformAddon.spec.config, a JSON object or nothing.
	Config []byte
	// ExtraEnv is appended. It may not set a variable the operator owns.
	ExtraEnv []corev1.EnvVar
}

// ServeInput is what the server's Deployment of one add-on is built from.
type ServeInput struct {
	// KubeconfigPath is the mounted kubeconfig init wrote.
	KubeconfigPath string
	// ExternalURL is kcp's public address (Platform.spec.apiURL). The
	// edges add-on requires it; agents use it, under a name of its own
	// too; the rest do not read it.
	ExternalURL string
	// ConsoleURL is the console's public address (Platform.spec.externalURL),
	// for the add-on whose pages a browser is sent back to (code).
	ConsoleURL string
	// ExternalCAFile is a mounted CA bundle the public address is verified
	// with, for the edges add-on to hand to agents. Empty is their system
	// pool. Entry.UsesExternalCA says whether the add-on reads it.
	ExternalCAFile string
	// TLSCertFile and TLSKeyFile, both set, make the serving port serve TLS.
	TLSCertFile, TLSKeyFile string
	// KCPClientCAFile is the mounted CA of the client certificate kcp
	// presents when it forwards a request. With TLSCertFile and TLSKeyFile,
	// the server believes what kcp forwards; without it, nothing.
	KCPClientCAFile string
	// Database is the Secret key holding the add-on's postgres:// URL.
	Database *corev1.SecretKeySelector
	// Runtime is the kro runtime cluster, for the add-on that runs on one.
	Runtime *RuntimeInput
	// DataDir is where the add-on's data volume is mounted; each of
	// Entry.DataDirs becomes a directory of it. Empty leaves the add-on on
	// its temporary directory.
	DataDir string
	// PublicURL is the address the add-on's public listener is reached at
	// from outside, when the operator knows one (a route it made). The
	// config key of the same variable wins over it.
	PublicURL string
	// Config is PlatformAddon.spec.config, a JSON object or nothing.
	Config []byte
	// ExtraEnv is appended. It may not set a variable the operator owns.
	ExtraEnv []corev1.EnvVar
}

// RuntimeInput is a kro runtime cluster and the Gateway of it that serves
// the apps of Instances (RuntimeCluster.spec).
type RuntimeInput struct {
	// KubeconfigPath is the mounted kubeconfig of the runtime cluster.
	KubeconfigPath string
	// GatewayName and GatewayNamespace are the Gateway an Instance's
	// HTTPRoutes attach to. Empty leaves the add-on's own default, a
	// Gateway few clusters have.
	GatewayName, GatewayNamespace string
	// AppBaseDomain is the zone apps are served under.
	AppBaseDomain string
	// AppPublicPort is the port apps are reached on; 0 and 443 are the
	// default and set nothing.
	AppPublicPort int32
	// AddonGatewayName and AddonGatewayNamespace are the Gateway kcp reaches
	// add-ons run as Instances through (RuntimeCluster.spec.addonGateway).
	// Empty, the add-ons' TLSRoutes attach to the Gateway above.
	AddonGatewayName, AddonGatewayNamespace string
	// AddonBaseDomain is the domain add-ons are served to kcp under; empty
	// is AppBaseDomain.
	AddonBaseDomain string
	// AddonPort is the port of that Gateway's TLS listener; 0 and 443 are
	// the default and set nothing.
	AddonPort int32
	// AddonEndpointCACertFile and AddonEndpointCAKeyFile are the mounted
	// CA an add-on Instance's serving certificate is issued from, which kcp
	// trusts. Empty, such an Instance cannot run and says so.
	AddonEndpointCACertFile, AddonEndpointCAKeyFile string
}

// InitArgs are the init container's args. The image's entrypoint is the
// add-on's binary.
func (e Entry) InitArgs(in InitInput) ([]string, error) {
	if in.URL == "" {
		return nil, fmt.Errorf("init of the %s add-on needs the URL kcp reaches its server at", e.Name)
	}
	args := []string{"init", "--url=" + in.URL}
	if in.WriteKubeconfigSecret != "" {
		args = append(args, "--write-kubeconfig-secret="+in.WriteKubeconfigSecret)
	}
	if in.WriteKubeconfigFile != "" {
		args = append(args, "--write-kubeconfig="+in.WriteKubeconfigFile)
	}
	return args, nil
}

// InitEnv is the init container's environment: the kubeconfig it installs
// with, and what of the config and the extra variables init reads.
func (e Entry) InitEnv(in InitInput) ([]corev1.EnvVar, error) {
	if in.AdminKubeconfigPath == "" {
		return nil, fmt.Errorf("init of the %s add-on needs a kubeconfig for %s", e.Name, e.Workspace())
	}
	owned := []corev1.EnvVar{{Name: InitKubeconfigEnv, Value: in.AdminKubeconfigPath}}
	config, err := e.configEnvFor(in.Config, func(s Setting) bool { return s.Init })
	if err != nil {
		return nil, err
	}
	return e.assemble(owned, config, in.ExtraEnv)
}

// ServeArgs are the server container's args.
func (e Entry) ServeArgs() []string {
	return []string{"serve"}
}

// ServeEnv is the server container's environment.
func (e Entry) ServeEnv(in ServeInput) ([]corev1.EnvVar, error) {
	if in.KubeconfigPath == "" {
		return nil, fmt.Errorf("the %s add-on's server needs the kubeconfig its init wrote", e.Name)
	}
	owned := []corev1.EnvVar{
		{Name: ServeKubeconfigEnv, Value: in.KubeconfigPath},
		{Name: PortEnv, Value: strconv.Itoa(int(e.Port))},
	}
	if (in.TLSCertFile == "") != (in.TLSKeyFile == "") {
		return nil, fmt.Errorf("the %s add-on serves TLS with a certificate and its key: only one of the two is given", e.Name)
	}
	if in.TLSCertFile != "" {
		owned = append(owned,
			corev1.EnvVar{Name: e.TLSCertEnv(), Value: in.TLSCertFile},
			corev1.EnvVar{Name: e.TLSKeyEnv(), Value: in.TLSKeyFile})
	}
	if in.KCPClientCAFile != "" {
		owned = append(owned, corev1.EnvVar{Name: e.KCPClientCAEnv(), Value: in.KCPClientCAFile})
	}

	if external, reads := e.Setting(ExternalURLEnv); reads {
		if in.ExternalURL == "" && external.Level == Required {
			return nil, fmt.Errorf("the %s add-on needs kcp's public address (%s)", e.Name, ExternalURLEnv)
		}
		if in.ExternalURL != "" {
			owned = append(owned, corev1.EnvVar{Name: ExternalURLEnv, Value: in.ExternalURL})
		}
	}
	if _, reads := e.Setting(ActionsExternalURLEnv); reads && in.ExternalURL != "" {
		owned = append(owned, corev1.EnvVar{Name: ActionsExternalURLEnv, Value: in.ExternalURL})
	}
	if _, reads := e.Setting(ConsoleURLEnv); reads && in.ConsoleURL != "" {
		owned = append(owned, corev1.EnvVar{Name: ConsoleURLEnv, Value: in.ConsoleURL})
	}
	if in.ExternalCAFile != "" && e.UsesExternalCA() {
		owned = append(owned, corev1.EnvVar{Name: ExternalCAFileEnv, Value: in.ExternalCAFile})
	}

	// Who this replica is to its peers, for the add-on whose replicas
	// reach each other.
	if _, reads := e.Setting("POD_IP"); reads {
		owned = append(owned,
			corev1.EnvVar{Name: "POD_NAME", ValueFrom: fieldRef("metadata.name")},
			corev1.EnvVar{Name: "POD_IP", ValueFrom: fieldRef("status.podIP")})
	}
	for _, listener := range e.Listeners {
		value := strconv.Itoa(int(listener.Port))
		if listener.AddrEnv {
			value = ":" + value
		}
		owned = append(owned, corev1.EnvVar{Name: listener.Env, Value: value})
	}

	if in.Database != nil {
		if e.Database == nil {
			return nil, fmt.Errorf("the %s add-on has no database", e.Name)
		}
		owned = append(owned, corev1.EnvVar{
			Name:      e.Database.Env,
			ValueFrom: &corev1.EnvVarSource{SecretKeyRef: in.Database.DeepCopy()},
		})
	}

	if in.Runtime != nil {
		if !e.RuntimeCluster {
			return nil, fmt.Errorf("the %s add-on runs on no runtime cluster", e.Name)
		}
		runtime, err := e.runtimeEnv(*in.Runtime)
		if err != nil {
			return nil, err
		}
		owned = append(owned, runtime...)
	}

	if in.DataDir != "" {
		for _, dir := range e.DataDirs {
			owned = append(owned, corev1.EnvVar{Name: dir.Env, Value: path.Join(in.DataDir, dir.Subdir)})
		}
	}

	config, err := e.configEnvFor(in.Config, func(s Setting) bool { return s.Serve })
	if err != nil {
		return nil, err
	}
	if public, has := e.PublicListener(); has && public.URLEnv != "" && in.PublicURL != "" {
		if !slices.ContainsFunc(config, func(v corev1.EnvVar) bool { return v.Name == public.URLEnv }) {
			config = append(config, corev1.EnvVar{Name: public.URLEnv, Value: in.PublicURL})
		}
	}
	return e.assemble(owned, config, in.ExtraEnv)
}

// runtimeEnv are the variables naming the runtime cluster and its Gateway.
func (e Entry) runtimeEnv(in RuntimeInput) ([]corev1.EnvVar, error) {
	if in.KubeconfigPath == "" {
		return nil, fmt.Errorf("the %s add-on's runtime cluster has no kubeconfig", e.Name)
	}
	if (in.GatewayName == "") != (in.GatewayNamespace == "") {
		return nil, fmt.Errorf("the %s add-on's runtime Gateway needs both a name and a namespace", e.Name)
	}
	env := []corev1.EnvVar{{Name: "KRO_KUBECONFIG", Value: in.KubeconfigPath}}
	if in.AppBaseDomain != "" {
		env = append(env, corev1.EnvVar{Name: "RAILGRID_APP_BASE_DOMAIN", Value: in.AppBaseDomain})
	}
	if in.GatewayName != "" {
		env = append(env,
			corev1.EnvVar{Name: "RAILGRID_GATEWAY_NAME", Value: in.GatewayName},
			corev1.EnvVar{Name: "RAILGRID_GATEWAY_NAMESPACE", Value: in.GatewayNamespace})
	}
	if in.AppPublicPort != 0 && in.AppPublicPort != 443 {
		env = append(env, corev1.EnvVar{Name: "RAILGRID_APP_PUBLIC_PORT", Value: strconv.Itoa(int(in.AppPublicPort))})
	}
	if (in.AddonGatewayName == "") != (in.AddonGatewayNamespace == "") {
		return nil, fmt.Errorf("the %s add-on's add-on Gateway needs both a name and a namespace", e.Name)
	}
	if in.AddonGatewayName != "" {
		env = append(env,
			corev1.EnvVar{Name: "RAILGRID_ADDON_GATEWAY_NAME", Value: in.AddonGatewayName},
			corev1.EnvVar{Name: "RAILGRID_ADDON_GATEWAY_NAMESPACE", Value: in.AddonGatewayNamespace})
		if in.AddonPort != 0 && in.AddonPort != 443 {
			env = append(env, corev1.EnvVar{Name: "RAILGRID_ADDON_PUBLIC_PORT", Value: strconv.Itoa(int(in.AddonPort))})
		}
	}
	if in.AddonBaseDomain != "" {
		env = append(env, corev1.EnvVar{Name: "RAILGRID_ADDON_BASE_DOMAIN", Value: in.AddonBaseDomain})
	}
	if (in.AddonEndpointCACertFile == "") != (in.AddonEndpointCAKeyFile == "") {
		return nil, fmt.Errorf("the %s add-on's add-on endpoint CA needs both a certificate and a key", e.Name)
	}
	if in.AddonEndpointCACertFile != "" {
		env = append(env,
			corev1.EnvVar{Name: "RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE", Value: in.AddonEndpointCACertFile},
			corev1.EnvVar{Name: "RAILGRID_ADDON_ENDPOINT_CA_KEY_FILE", Value: in.AddonEndpointCAKeyFile})
	}
	return env, nil
}

// configEnvFor is the config's variables that a subcommand reads. The whole
// config is validated either way.
func (e Entry) configEnvFor(raw []byte, reads func(Setting) bool) ([]corev1.EnvVar, error) {
	all, err := e.ConfigEnv(raw)
	if err != nil {
		return nil, err
	}
	var env []corev1.EnvVar
	for _, v := range all {
		if setting, ok := e.Setting(v.Name); ok && reads(setting) {
			env = append(env, v)
		}
	}
	return env, nil
}

// assemble is a container's environment: what the operator sets, then the
// config's, then the extra variables. An extra variable replaces the
// config's of the same name, and may not name one the operator owns: those
// say where things are mounted and listen, which the rest of the pod is
// built around.
func (e Entry) assemble(owned, config, extra []corev1.EnvVar) ([]corev1.EnvVar, error) {
	for _, v := range extra {
		if setting, ok := e.Setting(v.Name); ok && setting.Source == FromOperator {
			return nil, fmt.Errorf("the operator sets %s for the %s add-on; it cannot be set in env", v.Name, e.Name)
		}
	}
	env := slices.Clone(owned)
	for _, v := range config {
		if !slices.ContainsFunc(extra, func(x corev1.EnvVar) bool { return x.Name == v.Name }) {
			env = append(env, v)
		}
	}
	return append(env, extra...), nil
}

func fieldRef(path string) *corev1.EnvVarSource {
	return &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: path}}
}

// ContainerPorts are the server container's ports: the serving port, the
// add-on's other listeners and the metrics listener.
func (e Entry) ContainerPorts() []corev1.ContainerPort {
	ports := []corev1.ContainerPort{{Name: ServingPortName, ContainerPort: e.Port, Protocol: corev1.ProtocolTCP}}
	for _, listener := range e.Listeners {
		ports = append(ports, corev1.ContainerPort{Name: listener.Name, ContainerPort: listener.Port, Protocol: corev1.ProtocolTCP})
	}
	return append(ports, corev1.ContainerPort{Name: MetricsPortName, ContainerPort: MetricsPort, Protocol: corev1.ProtocolTCP})
}

// ServicePorts are the ports of the add-on's Service: the serving port,
// which the URL init registers names, and a public listener, for a route to
// point at. A listener between replicas is reached by pod IP and metrics are
// scraped from pods, so neither is here.
func (e Entry) ServicePorts() []corev1.ServicePort {
	ports := []corev1.ServicePort{{
		Name: ServingPortName, Port: e.Port, TargetPort: intstr.FromString(ServingPortName), Protocol: corev1.ProtocolTCP,
	}}
	for _, listener := range e.Listeners {
		if listener.Scope != ScopePublic {
			continue
		}
		ports = append(ports, corev1.ServicePort{
			Name: listener.Name, Port: listener.Port, TargetPort: intstr.FromString(listener.Name), Protocol: corev1.ProtocolTCP,
		})
	}
	return ports
}

// ReadinessProbe asks the serving port whether this replica is watching the
// workspaces that bound the add-on. tls says the server was given a
// certificate.
func (e Entry) ReadinessProbe(tls bool) *corev1.Probe {
	probe := servingProbe(ReadinessPath, tls)
	probe.PeriodSeconds = 5
	return probe
}

// LivenessProbe asks the serving port whether the process answers. The port
// opens only once kcp has answered the add-on, however long that takes, so
// the probe gives a start that long before it counts: a server waiting for
// kcp is restarted every five minutes, not every few seconds.
func (e Entry) LivenessProbe(tls bool) *corev1.Probe {
	probe := servingProbe(LivenessPath, tls)
	probe.InitialDelaySeconds = 300
	probe.PeriodSeconds = 20
	return probe
}

func servingProbe(path string, tls bool) *corev1.Probe {
	scheme := corev1.URISchemeHTTP
	if tls {
		scheme = corev1.URISchemeHTTPS
	}
	return &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
		Path: path, Port: intstr.FromString(ServingPortName), Scheme: scheme,
	}}}
}

// CheckReplicas says whether the add-on may run replicas replicas with env,
// the environment ServeEnv rendered. One replica always may.
func (e Entry) CheckReplicas(replicas int32, env []corev1.EnvVar) error {
	if replicas <= 1 {
		return nil
	}
	if e.Replicas.Max > 0 && replicas > e.Replicas.Max {
		return fmt.Errorf("the %s add-on runs at most %d replica(s), not %d: %s", e.Name, e.Replicas.Max, replicas, e.Replicas.Description)
	}
	for _, need := range e.Replicas.Needs {
		// The last of a name is the one a container gets.
		var value string
		var set bool
		for _, v := range env {
			if v.Name == need.Name {
				value, set = v.Value, v.Value != "" || v.ValueFrom != nil
			}
		}
		switch {
		case need.Value == "" && !set:
			return fmt.Errorf("%d replicas of the %s add-on need %s: %s", replicas, e.Name, need.Name, need.Reason)
		case need.Value != "" && value != need.Value:
			return fmt.Errorf("%d replicas of the %s add-on need %s=%s: %s", replicas, e.Name, need.Name, need.Value, need.Reason)
		}
	}
	return nil
}
