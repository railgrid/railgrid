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

package resources

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// An add-on with placement Hub runs inside the hub's process. The two
// controllers meet in one object: the add-on controller renders what the
// add-on needs of the hub's pod (its environment, its volumes) into a
// ConfigMap, the HostedAddon, and the hub sub-reconciler merges every such
// ConfigMap of its Platform into the hub's pod, and says on the pod template
// which ones it carries, and at which hash (AnnotationHostedAddons). The
// add-on is served by the hub once a rolled-out hub template names it.
const (
	// LabelHostedIn is on a HostedAddon ConfigMap and carries the name of
	// the Platform whose hub hosts the add-on.
	LabelHostedIn = operatorv1alpha1.GroupName + "/hosted-in"

	// HostedAddonKey is the HostedAddon's key in its ConfigMap.
	HostedAddonKey = "hosted-addon.json"

	// AnnotationHostedAddons is on the hub's pod template: the add-ons it
	// hosts, "<name>=<hash>" joined by commas, sorted.
	AnnotationHostedAddons = operatorv1alpha1.GroupName + "/hosted-addons"

	// HubTLSDir is where the hub's serving certificate is mounted, with the
	// internal CA, which also signs the client certificate kcp presents to
	// add-ons (KCPAddonClientName): the hub believes kcp for the add-ons it
	// hosts by that CA.
	HubTLSDir = "/etc/railgrid/hub-tls"

	// hostedDir is where the files of hosted add-ons are mounted in the
	// hub's pod, each under its name; hostedDataDir their data directories.
	hostedDir     = "/etc/railgrid/addons"
	hostedDataDir = "/var/lib/railgrid/addons"
	// HostedSharedDir is where files that are the same for every hosted
	// add-on are mounted once (the CA bundle of the Platform's public
	// address).
	HostedSharedDir = "/etc/railgrid/addons-shared"
)

// HostedAddon is what one hosted add-on needs of the hub's pod.
type HostedAddon struct {
	// Name is the add-on's name, which is also the module the hub runs and
	// the path it serves it at: /services/<name>.
	Name string `json:"name"`
	// KubeconfigPath is the mounted kubeconfig the add-on's init wrote, for
	// --hosted-addon-kubeconfig.
	KubeconfigPath string `json:"kubeconfigPath"`
	// Env is the add-on's environment. The hub's container gets it as is;
	// an add-on whose variable is set differently by the hub or by another
	// hosted add-on is not hosted.
	Env []corev1.EnvVar `json:"env,omitempty"`
	// Volumes and VolumeMounts are the add-on's files. A volume or a mount
	// that is the same for two add-ons (a shared one) is put on the pod once.
	Volumes      []corev1.Volume      `json:"volumes,omitempty"`
	VolumeMounts []corev1.VolumeMount `json:"volumeMounts,omitempty"`
	// Hash changes when anything above, or the content of a Secret it
	// reads, changes: the hub's template carries it, so that a change rolls
	// the hub, and the add-on knows the hub runs it as it is now.
	Hash string `json:"hash"`
}

// HostedAddonConfigMapName is the ConfigMap an add-on hosted in the hub
// describes itself in.
func HostedAddonConfigMapName(addon *operatorv1alpha1.PlatformAddon) string {
	return addonName(addon, "hosted")
}

// HostedAddonPath is where the hub serves a hosted add-on.
func HostedAddonPath(name string) string {
	return "/services/" + name
}

// HostedAddonURL is the address init registers for an add-on the hub hosts:
// the hub's virtual workspace listener, where kcp forwards /services, under
// the add-on's path.
func HostedAddonURL(platform *operatorv1alpha1.Platform, name string) string {
	return strings.TrimSuffix(HubBackendURL(platform), "/") + HostedAddonPath(name)
}

// HostedAddonDir is where a hosted add-on's files are mounted in the hub's
// pod, and HostedAddonDataDir its data directories.
func HostedAddonDir(name string) string     { return path.Join(hostedDir, name) }
func HostedAddonDataDir(name string) string { return path.Join(hostedDataDir, name) }

// HostedAddonVolumeName is the name of one of a hosted add-on's volumes in
// the hub's pod.
func HostedAddonVolumeName(name, volume string) string {
	return bounded("addon-" + name + "-" + volume)
}

// EncodeHostedAddon and DecodeHostedAddon are the HostedAddon's form in its
// ConfigMap.
func EncodeHostedAddon(h HostedAddon) (string, error) {
	data, err := json.Marshal(h)
	if err != nil {
		return "", fmt.Errorf("encoding the hosted add-on %s: %w", h.Name, err)
	}
	return string(data), nil
}

func DecodeHostedAddon(cm *corev1.ConfigMap) (HostedAddon, error) {
	var h HostedAddon
	raw, ok := cm.Data[HostedAddonKey]
	if !ok {
		return h, fmt.Errorf("ConfigMap %s/%s has no %s", cm.Namespace, cm.Name, HostedAddonKey)
	}
	if err := json.Unmarshal([]byte(raw), &h); err != nil {
		return h, fmt.Errorf("ConfigMap %s/%s: %w", cm.Namespace, cm.Name, err)
	}
	if h.Name == "" || h.KubeconfigPath == "" || h.Hash == "" {
		return h, fmt.Errorf("ConfigMap %s/%s names no add-on, kubeconfig or hash", cm.Namespace, cm.Name)
	}
	return h, nil
}

// FormatHostedAddons is AnnotationHostedAddons's value for the add-ons
// hosted at those hashes; ParseHostedAddons reads it back.
func FormatHostedAddons(hashes map[string]string) string {
	names := make([]string, 0, len(hashes))
	for name := range hashes {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+"="+hashes[name])
	}
	return strings.Join(parts, ",")
}

func ParseHostedAddons(value string) map[string]string {
	hashes := map[string]string{}
	for _, part := range strings.Split(value, ",") {
		name, hash, ok := strings.Cut(part, "=")
		if ok && name != "" {
			hashes[name] = hash
		}
	}
	return hashes
}
