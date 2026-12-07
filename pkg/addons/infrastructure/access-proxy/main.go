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

// Command railgrid-access-proxy is the access gate in front of one app the
// infrastructure add-on publishes. Templates render it as a component of
// their own graph (gateDeployment), and the app's HTTPRoute always points at
// it. It is configured with the environment variables read here and nothing
// else, serves on :8080, holds no credentials and has no Kubernetes client.
// The modes are described in config.go, Railgrid Auth in identity.go.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

func main() {
	config := Config{
		Mode:   Mode(strings.ToLower(env("RAILGRID_ACCESS_PROXY_MODE"))),
		Host:   env("RAILGRID_ACCESS_PROXY_HOST"),
		Routes: parseRoutes(env("RAILGRID_ACCESS_PROXY_ROUTES")),
		Instance: InstanceRef{
			Cluster:  env("RAILGRID_ACCESS_PROXY_INSTANCE_CLUSTER"),
			Group:    env("RAILGRID_ACCESS_PROXY_INSTANCE_GROUP"),
			Resource: env("RAILGRID_ACCESS_PROXY_INSTANCE_RESOURCE"),
			Name:     env("RAILGRID_ACCESS_PROXY_INSTANCE_NAME"),
		},
		HubURL:          env("RAILGRID_HUB_URL"),
		HubPublicURL:    env("RAILGRID_HUB_PUBLIC_URL"),
		HubInsecure:     strings.EqualFold(env("RAILGRID_HUB_INSECURE_SKIP_TLS_VERIFY"), "true"),
		RailgridAuth:    strings.EqualFold(env("RAILGRID_ACCESS_PROXY_RAILGRID_AUTH"), "true"),
		AuthIssuer:      env("RAILGRID_AUTH_ISSUER"),
		AuthAudience:    env("RAILGRID_AUTH_AUDIENCE"),
		AuthEnvironment: env("RAILGRID_AUTH_ENVIRONMENT"),
		AuthInstanceUID: env("RAILGRID_AUTH_INSTANCE_UID"),
		AuthOrigin:      env("RAILGRID_AUTH_ORIGIN"),
	}

	proxy, err := New(config)
	if err != nil {
		log.Fatalf("access proxy configuration invalid: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("railgrid-access-proxy: serving %s mode=%s railgridAuth=%t routes=%d listen=%s", config.Host, config.Mode, config.RailgridAuth, len(config.Routes), ListenAddress)
	if err := proxy.Serve(ctx); err != nil {
		log.Fatalf("access proxy exited: %v", err)
	}
}

// parseRoutes reads RAILGRID_ACCESS_PROXY_ROUTES: comma-separated
// prefix=target pairs.
func parseRoutes(raw string) []Route {
	var routes []Route
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		prefix, target, ok := strings.Cut(entry, "=")
		if !ok {
			// Let the configuration check produce the error with full context.
			routes = append(routes, Route{Prefix: entry})
			continue
		}
		routes = append(routes, Route{Prefix: strings.TrimSpace(prefix), Target: strings.TrimSpace(target)})
	}
	return routes
}

func env(key string) string {
	return strings.TrimSpace(os.Getenv(key))
}
