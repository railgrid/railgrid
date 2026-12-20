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
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// The Studio's web search and browser, one of each for the local railgrid,
// as the dev platform runs them (railgrid/ops cicd/apps/railgrid-dev/
// studio-tools.yaml). Without them every workspace's Studio runs a SearXNG
// and a Playwright MCP browser of its own as infrastructure Instances; with
// the agents add-on's studioSearchURL and studioBrowserURL set it uses these,
// for search, browsing and project thumbnails.
const (
	studioNamespace = "railgrid-studio"

	// The images are the dev platform's, by digest: update tag and digest
	// together.
	// searxng/searxng 2026.12.19-d32e8c0b9
	studioSearchImage = "docker.io/searxng/searxng@sha256:fef6fc765bbf465797b1aa22373b0f034ed2b92943f39ded6d91ab6a7704b84d"
	// Playwright MCP 1.63.0-alpha-2026-08-05, the one the infrastructure
	// add-on's browser template runs.
	studioBrowserImage = "mcr.microsoft.com/playwright/mcp@sha256:18c0a9c934004fe9580cc79f1e8e6e6cde7c667348b215335e8a23fd3e509804"

	studioSearchPort  = 8080
	studioBrowserPort = 8931
)

// studioSearchURL and studioBrowserURL are the addresses the agents add-on
// calls. The browser answers only for the host and port it is told
// (--allowed-hosts), so the URL's host is the Service's full name.
func studioSearchURL() string {
	return fmt.Sprintf("http://search.%s.svc.cluster.local:%d", studioNamespace, studioSearchPort)
}

func studioBrowserHost() string {
	return fmt.Sprintf("browser.%s.svc.cluster.local:%d", studioNamespace, studioBrowserPort)
}

func studioBrowserURL() string { return "http://" + studioBrowserHost() + "/mcp" }

// needsStudioTools says whether the add-ons use the Studio's tools: the
// agents add-on is the one that does.
func (e *environment) needsStudioTools() bool {
	return slices.Contains(e.Addons, "agents")
}

// agentsConfig is the agents add-on's spec.config: the shared tools.
func agentsConfig() ([]byte, error) {
	return json.Marshal(map[string]string{
		"studioSearchURL":  studioSearchURL(),
		"studioBrowserURL": studioBrowserURL(),
	})
}

// studioManifests are the two servers, their Services and the NetworkPolicy
// that contains them.
//
// Neither server authenticates, and the browser goes wherever a model sends
// it. The policy lets in the railgrid namespace only (the hub hosts most
// add-ons, agents runs in a pod of its own), and lets out DNS, the Gateway
// (the console, the API and the apps' previews, which a thumbnail loads) and
// the public internet; every other private address is refused, so a page
// reaches no other pod or Service and nothing on this machine's network.
// kind's default network plugin enforces it.
//
// The browser accepts the previews' certificates, which the local CA signs
// and Chromium does not trust.
func studioManifests() string {
	r := strings.NewReplacer(
		"NAMESPACE", studioNamespace,
		"PLATFORM_NAMESPACE", platformNamespace,
		"GATEWAY_NAMESPACE", gatewayNamespace,
		"SEARCH_IMAGE", studioSearchImage,
		"BROWSER_IMAGE", studioBrowserImage,
		"SEARCH_PORT", fmt.Sprint(studioSearchPort),
		"BROWSER_PORT", fmt.Sprint(studioBrowserPort),
		"BROWSER_HOST", studioBrowserHost(),
	)
	return r.Replace(studioTemplate)
}

// studioTemplate's placeholders are replaced left to right without overlap,
// so NAMESPACE inside PLATFORM_NAMESPACE or GATEWAY_NAMESPACE is not touched.
const studioTemplate = `---
apiVersion: v1
kind: Namespace
metadata:
  name: NAMESPACE
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: search-settings
  namespace: NAMESPACE
data:
  # The JSON format is what the add-on calls; SearXNG answers 403 for a
  # format that is not listed. No limiter: the only caller is railgrid.
  settings.yml: |
    use_default_settings: true
    search:
      formats:
        - html
        - json
    server:
      limiter: false
      public_instance: false
      image_proxy: false
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: search
  namespace: NAMESPACE
  labels:
    app.kubernetes.io/name: search
    app.kubernetes.io/part-of: studio-tools
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: search
  template:
    metadata:
      labels:
        app.kubernetes.io/name: search
        app.kubernetes.io/part-of: studio-tools
    spec:
      automountServiceAccountToken: false
      enableServiceLinks: false
      securityContext:
        runAsNonRoot: true
        runAsUser: 65532
        runAsGroup: 65532
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: searxng
          image: SEARCH_IMAGE
          # SearXNG refuses to start with its default secret key; nothing
          # it signs outlives the pod, so one is made at start.
          command:
            - /bin/sh
            - -c
            - SEARXNG_SECRET="$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')" exec /usr/local/searxng/entrypoint.sh
          env:
            - name: GRANIAN_HOST
              value: "0.0.0.0"
            - name: GRANIAN_PORT
              value: "SEARCH_PORT"
          ports:
            - name: http
              containerPort: SEARCH_PORT
          readinessProbe:
            httpGet:
              path: /healthz
              port: http
            periodSeconds: 10
          resources:
            requests:
              cpu: 50m
              memory: 128Mi
            limits:
              memory: 512Mi
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities:
              drop: ["ALL"]
          volumeMounts:
            - name: settings
              mountPath: /etc/searxng/settings.yml
              subPath: settings.yml
              readOnly: true
            - name: cache
              mountPath: /var/cache/searxng
            - name: tmp
              mountPath: /tmp
      volumes:
        - name: settings
          configMap:
            name: search-settings
        - name: cache
          emptyDir: {}
        - name: tmp
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: search
  namespace: NAMESPACE
spec:
  selector:
    app.kubernetes.io/name: search
  ports:
    - name: http
      port: SEARCH_PORT
      targetPort: http
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: browser
  namespace: NAMESPACE
  labels:
    app.kubernetes.io/name: browser
    app.kubernetes.io/part-of: studio-tools
spec:
  # An MCP session lives in the browser process that started it: one
  # replica, replaced and never overlapped.
  replicas: 1
  strategy:
    type: Recreate
  selector:
    matchLabels:
      app.kubernetes.io/name: browser
  template:
    metadata:
      labels:
        app.kubernetes.io/name: browser
        app.kubernetes.io/part-of: studio-tools
    spec:
      automountServiceAccountToken: false
      enableServiceLinks: false
      securityContext:
        runAsNonRoot: true
        runAsUser: 1000
        runAsGroup: 1000
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: browser
          image: BROWSER_IMAGE
          # Added to the image's entrypoint
          # (node /app/cli.js --headless --browser chromium --no-sandbox).
          # --allowed-hosts must stay the host and port of studioBrowserURL:
          # any other Host is answered 403. --isolated gives each MCP
          # session a browser context of its own.
          args:
            - --port
            - "BROWSER_PORT"
            - --host
            - "0.0.0.0"
            - --allowed-hosts
            - BROWSER_HOST
            - --isolated
            - --ignore-https-errors
          ports:
            - name: http
              containerPort: BROWSER_PORT
          readinessProbe:
            tcpSocket:
              port: http
            initialDelaySeconds: 5
            periodSeconds: 10
          resources:
            requests:
              cpu: 100m
              memory: 512Mi
            limits:
              memory: 2Gi
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
          volumeMounts:
            # Chromium's renderers share memory here; the default 64Mi kills
            # tabs.
            - name: dshm
              mountPath: /dev/shm
      volumes:
        - name: dshm
          emptyDir:
            medium: Memory
            sizeLimit: 512Mi
---
apiVersion: v1
kind: Service
metadata:
  name: browser
  namespace: NAMESPACE
spec:
  selector:
    app.kubernetes.io/name: browser
  ports:
    - name: http
      port: BROWSER_PORT
      targetPort: http
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: studio-tools
  namespace: NAMESPACE
spec:
  podSelector: {}
  policyTypes:
    - Ingress
    - Egress
  ingress:
    - from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: PLATFORM_NAMESPACE
      ports:
        - protocol: TCP
          port: SEARCH_PORT
        - protocol: TCP
          port: BROWSER_PORT
  egress:
    - to:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: kube-system
          podSelector:
            matchLabels:
              k8s-app: kube-dns
      ports:
        - protocol: UDP
          port: 53
        - protocol: TCP
          port: 53
    - to:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: GATEWAY_NAMESPACE
    - to:
        - ipBlock:
            cidr: 0.0.0.0/0
            except:
              - 10.0.0.0/8
              - 172.16.0.0/12
              - 192.168.0.0/16
              - 100.64.0.0/10
              - 169.254.0.0/16
              - 127.0.0.0/8
      ports:
        - protocol: TCP
          port: 80
        - protocol: TCP
          port: 443
`
