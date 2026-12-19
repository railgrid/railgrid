// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package catalog

import "strconv"

// definitions are the five first-party add-ons, each after the ones it
// requires. Requires is filled from the manifests (load).
func definitions() []Entry {
	return []Entry{edges(), code(), infrastructure(), ai(), agents()}
}

// commonSettings are the variables every add-on reads the same way.
func commonSettings(e Entry) []Setting {
	return []Setting{
		{
			Name: InitKubeconfigEnv, Init: true, Level: Required, Source: FromOperator,
			Description: "kubeconfig init installs the add-on with: kcp's admin, addressed at " + e.Workspace() +
				". The server's kubeconfig init writes names the same address, so it must be one the server's pod reaches.",
		},
		{
			Name: e.KubeconfigEnv(), Init: true, Serve: true, Level: Required, Source: FromOperator,
			Description: "kubeconfig the server runs with, which init wrote. init reads it too, before " + InitKubeconfigEnv +
				", so it is left unset there. Unset for serve, the add-on falls back to the pod's own cluster, which is never right.",
		},
		{
			Name: e.URLEnv(), Init: true, Level: Required, Source: FromOperator, Flag: "--url",
			Description: "address kcp reaches the server at to forward the add-on's verbs: its Service.",
		},
		{
			Name: PortEnv, Serve: true, Level: Optional, Source: FromOperator, Default: strconv.Itoa(int(e.Port)),
			Description: "serving port.",
		},
		{
			Name: e.TLSCertEnv(), Serve: true, Level: Optional, Source: FromOperator,
			Description: "certificate file; with " + e.TLSKeyEnv() + " the serving port serves TLS instead of plain HTTP.",
		},
		{
			Name: e.TLSKeyEnv(), Serve: true, Level: Optional, Source: FromOperator,
			Description: "key file of " + e.TLSCertEnv() + ".",
		},
		{
			Name: e.KCPClientCAEnv(), Serve: true, Level: Required, Source: FromOperator,
			Description: "CA file of the client certificate kcp presents when it forwards a request: the Platform's internal CA, which issues that certificate " +
				"(Secret <platform>-kcp-addon-client; embedded kcp and kcp-operator's shards are given it by the operator, an external kcp by its administrator). " +
				"The server believes who kcp says a request is from only over a connection presenting it; without it, and TLS, nothing kcp forwards is served.",
		},
		{
			Name: MetricsEnv, Serve: true, Level: Optional, Source: FromUser, Default: ":9090",
			Description: "address of the Prometheus listener; set but empty turns it off.",
		},
	}
}

// s3Settings and s3Config are the S3 store three add-ons can keep their
// files in, each under its own prefix. The two keys are the user's to pass
// from a Secret; without them the AWS credential chain is used.
func s3Settings(prefix string) []Setting {
	setting := func(name, description string) Setting {
		return Setting{Name: prefix + "_S3_" + name, Serve: true, Level: Optional, Source: FromConfig, Description: description}
	}
	endpoint := setting("ENDPOINT", "S3 endpoint, host[:port]. Required by the s3 store.")
	bucket := setting("BUCKET", "bucket of the s3 store.")
	useSSL := setting("USE_SSL", "whether the endpoint is reached over TLS.")
	useSSL.Default = "true"
	createBucket := setting("CREATE_BUCKET", "create the bucket when it is missing.")
	createBucket.Default = "false"
	accessKey := setting("ACCESS_KEY_ID", "access key of the s3 store.")
	accessKey.Source, accessKey.Secret = FromUser, true
	secretKey := setting("SECRET_ACCESS_KEY", "secret key of the s3 store.")
	secretKey.Source, secretKey.Secret = FromUser, true
	return []Setting{
		endpoint, bucket,
		setting("REGION", "region of the bucket."),
		setting("PREFIX", "key prefix inside the bucket."),
		useSSL, createBucket, accessKey, secretKey,
	}
}

func s3Config(prefix string) []ConfigKey {
	return []ConfigKey{
		{Key: "s3Endpoint", Env: prefix + "_S3_ENDPOINT", Type: String},
		{Key: "s3Bucket", Env: prefix + "_S3_BUCKET", Type: String},
		{Key: "s3Region", Env: prefix + "_S3_REGION", Type: String},
		{Key: "s3Prefix", Env: prefix + "_S3_PREFIX", Type: String},
		{Key: "s3UseSSL", Env: prefix + "_S3_USE_SSL", Type: Bool},
		{Key: "s3CreateBucket", Env: prefix + "_S3_CREATE_BUCKET", Type: Bool},
	}
}

var storeKinds = []string{"file", "s3"}

// edges terminates the tunnels edge agents dial. Agents reach it through kcp,
// on their edge's proxy verb, so it has no public listener of its own. A
// tunnel is held by the replica the agent reached; with POD_IP set the other
// replicas relay to it over a listener only pods reach.
func edges() Entry {
	return Entry{
		Name:      "edges",
		Component: "railgrid-edges",
		Port:      8088,
		Listeners: []Listener{{
			Name: "peers", Port: 8090, Env: "EDGES_INTERNAL_PORT", Scope: ScopePods,
			Description: "relay between replicas: a replica reaches a tunnel another one holds through it, by pod IP, with the add-on's own token. Opened only when POD_IP is set.",
		}},
		Replicas: Replicas{
			Needs:       []EnvCondition{{Name: "POD_IP", Reason: "replicas relay tunnels to each other by pod IP"}},
			Description: "safe with POD_IP set: reconcilers are leader-elected and tunnels are relayed between replicas.",
		},
		Settings: []Setting{
			{
				Name: ExternalURLEnv, Serve: true, Level: Required, Source: FromOperator,
				Description: "kcp's public address, written into every agent credential: agents dial it.",
			},
			{
				Name: ExternalCAFileEnv, Serve: true, Level: Optional, Source: FromOperator,
				Description: "file with the CA bundle (PEM) agents verify kcp's public address with; unset, their system pool.",
			},
			{
				Name: "RAILGRID_HUB_CA_DATA", Serve: true, Level: Optional, Source: FromUser,
				Description: "the same bundle inline; RAILGRID_HUB_CA_FILE wins.",
			},
			{
				Name: "POD_NAME", Serve: true, Level: Optional, Source: FromOperator, Default: "the hostname",
				Description: "this replica's name in the tunnel registry.",
			},
			{
				Name: "POD_IP", Serve: true, Level: Recommended, Source: FromOperator,
				Description: "this replica's address for its peers. Unset, tunnels are not relayed between replicas and only one may run.",
			},
			{
				Name: "EDGES_INTERNAL_PORT", Serve: true, Level: Optional, Source: FromOperator, Default: "8090",
				Description: "port of the relay listener.",
			},
			{
				Name: "RAILGRID_EDGES_ALLOW_UNVERIFIED_SSH_HOST_KEY", Serve: true, Level: Optional, Source: FromConfig, Default: "false",
				Description: "open SSH sessions to LinuxServers with no known host key without verifying the server.",
			},
		},
		Config: []ConfigKey{
			{Key: "allowUnverifiedSSHHostKey", Env: "RAILGRID_EDGES_ALLOW_UNVERIFIED_SSH_HOST_KEY", Type: Bool},
		},
	}
}

// code manages repositories on a git host. It holds no credential of its own
// for one: every Connection brings its account's token, kept in the
// workspace. The only secret it can be given is a GitHub OAuth App's.
func code() Entry {
	settings := []Setting{
		{
			Name: ConsoleURLEnv, Serve: true, Level: Recommended, Source: FromOperator,
			Description: "the console's public address, from which the default GitHub OAuth callback is derived.",
		},
		{
			Name: "GITHUB_OAUTH_CLIENT_ID", Serve: true, Level: Optional, Source: FromUser,
			Description: "a GitHub OAuth App's client id; with the secret it turns \"Connect with GitHub\" on. Without them a Connection is made by pasting a token.",
		},
		{
			Name: "GITHUB_OAUTH_CLIENT_SECRET", Serve: true, Level: Optional, Source: FromUser, Secret: true,
			Description: "the OAuth App's client secret.",
		},
		{
			Name: "GITHUB_OAUTH_REDIRECT_URL", Serve: true, Level: Optional, Source: FromConfig,
			Default:     ConsoleURLEnv + " + /addons/code/oauth-callback",
			Description: "the callback registered on the OAuth App.",
		},
		{
			Name: "GITHUB_OAUTH_SCOPES", Serve: true, Level: Optional, Source: FromUser,
			Default:     "repo, workflow, delete_repo, read:org, admin:public_key, read:packages",
			Description: "comma-separated scopes the flow asks for.",
		},
		{
			Name: "CODE_BUNDLE_STORE", Serve: true, Level: Optional, Source: FromConfig, Default: "file",
			Description: "where commit bundles and staged snapshots are kept: file (one replica) or s3.",
		},
		{
			Name: "CODE_COMMIT_BUNDLE_DIR", Serve: true, Level: Recommended, Source: FromOperator, Default: "a directory under the temporary one",
			Description: "directory of the file store.",
		},
		{
			Name: "CODE_PACKAGE_CRAWL_INTERVAL", Serve: true, Level: Optional, Source: FromUser,
			Description: "how often a Repository's packages are listed again, a Go duration.",
		},
		{
			Name: "RAILGRID_TENANT_CREDENTIALS_NAMESPACE", Serve: true, Level: Optional, Source: FromUser, Default: "default",
			Description: "namespace a Connection's secretRef resolves in when it names none.",
		},
	}
	return Entry{
		Name:      "code",
		Component: "railgrid-code",
		Port:      8083,
		DataDirs: []DataDir{
			// Transient: a bundle that is lost with its pod is uploaded again.
			{Env: "CODE_COMMIT_BUNDLE_DIR", Subdir: "bundles", Description: "commit bundles and staged git snapshots of the file store, in flight between an upload and the commit that consumes it"},
		},
		Replicas: Replicas{
			Needs: []EnvCondition{{Name: "CODE_BUNDLE_STORE", Value: "s3",
				Reason: "the file store is one replica's disk: the replica that takes an upload and the leader that consumes it must share it"}},
			Description: "safe with CODE_BUNDLE_STORE=s3; the default file store is for one replica.",
		},
		Settings: append(settings, s3Settings("CODE")...),
		Config: append([]ConfigKey{
			{Key: "githubOAuthRedirectURL", Env: "GITHUB_OAUTH_REDIRECT_URL", Type: String},
			{Key: "bundleStore", Env: "CODE_BUNDLE_STORE", Type: String, Enum: storeKinds},
		}, s3Config("CODE")...),
	}
}

// infrastructure runs Instances on a kro runtime cluster, with that cluster's
// credential, and exposes their apps through that cluster's Gateway. Its init
// also seeds the Templates the add-on ships.
func infrastructure() Entry {
	return Entry{
		Name:           "infrastructure",
		Component:      "railgrid-infrastructure",
		Port:           8084,
		RuntimeCluster: true,
		Replicas: Replicas{
			Description: "safe: reconcilers are leader-elected, and exec sessions are kept on the runtime cluster, not in a replica.",
		},
		Settings: []Setting{
			{
				Name: "KRO_KUBECONFIG", Serve: true, Level: Recommended, Source: FromOperator,
				Description: "kubeconfig of the kro runtime cluster. Unset in a pod, the add-on takes the pod's own cluster with the pod's service account; with neither, the catalog is published, Instances wait and every verb answers 503.",
			},
			{
				Name: "RAILGRID_APP_BASE_DOMAIN", Serve: true, Level: Recommended, Source: FromOperator,
				Description: "zone an Instance's app is served under. An Instance that exposes an app cannot be reconciled without one.",
			},
			{
				Name: "RAILGRID_GATEWAY_NAME", Serve: true, Level: Recommended, Source: FromOperator, Default: "cloudflare-tunnel",
				Description: "the runtime cluster's Gateway every Instance's HTTPRoutes attach to.",
			},
			{
				Name: "RAILGRID_GATEWAY_NAMESPACE", Serve: true, Level: Recommended, Source: FromOperator, Default: "cfgate-system",
				Description: "that Gateway's namespace, which tenant network policies also admit.",
			},
			{
				Name: "RAILGRID_APP_PUBLIC_PORT", Serve: true, Level: Optional, Source: FromOperator, Default: "none (443 implied)",
				Description: "port apps are reached on, appended to their URLs, when it is not 443.",
			},
			{
				Name: "RAILGRID_ADDON_GATEWAY_NAME", Serve: true, Level: Optional, Source: FromOperator, Default: "RAILGRID_GATEWAY_NAME",
				Description: "the runtime cluster's Gateway kcp reaches add-ons run as Instances through (RuntimeCluster spec.addonGateway): their TLSRoutes attach to it, so it needs a TLS listener in mode Passthrough.",
			},
			{
				Name: "RAILGRID_ADDON_GATEWAY_NAMESPACE", Serve: true, Level: Optional, Source: FromOperator, Default: "RAILGRID_GATEWAY_NAMESPACE",
				Description: "that Gateway's namespace, which tenant network policies also admit.",
			},
			{
				Name: "RAILGRID_ADDON_BASE_DOMAIN", Serve: true, Level: Optional, Source: FromOperator, Default: "RAILGRID_APP_BASE_DOMAIN",
				Description: "domain an add-on run as an Instance is served to kcp under.",
			},
			{
				Name: "RAILGRID_ADDON_PUBLIC_PORT", Serve: true, Level: Optional, Source: FromOperator, Default: "RAILGRID_APP_PUBLIC_PORT with the app Gateway, else none (443 implied)",
				Description: "port of the add-on Gateway's TLS listener, part of the address kcp dials, when it is not 443.",
			},
			{
				Name: "INFRASTRUCTURE_SKIP_SEED_TEMPLATES", Init: true, Level: Optional, Source: FromConfig, Default: "false",
				Description: "true keeps init from writing the Templates the add-on ships into the catalog (the flag form is --seed-templates=false).",
			},
			{
				Name: "RAILGRID_CODING_SANDBOX_ENABLED", Init: true, Serve: true, Level: Optional, Source: FromConfig, Default: "false",
				Description: "offer the universal coding sandbox Template. init then refuses to seed unless both images below are pinned by digest.",
			},
			{
				Name: "RAILGRID_DEV_IMAGE_UNIVERSAL", Init: true, Serve: true, Level: Optional, Source: FromConfig,
				Description: "the coding sandbox's image, pinned by digest. Any RAILGRID_DEV_IMAGE_<TOOLCHAIN> names the dev image of that toolchain the same way.",
			},
			{
				Name: "RAILGRID_DEV_AGENT_IMAGE", Init: true, Serve: true, Level: Optional, Source: FromConfig,
				Description: "the dev agent image injected into a development Instance, pinned by digest when the coding sandbox is on.",
			},
			{
				Name: "RAILGRID_TENANT_NETWORK_POLICY_ENABLED", Serve: true, Level: Optional, Source: FromConfig, Default: "false",
				Description: "isolate the ingress of each tenant's runtime namespace. Off also removes a policy the add-on made.",
			},
			{
				Name: "RAILGRID_TENANT_NETWORK_POLICY_ALLOWED_NAMESPACES", Serve: true, Level: Optional, Source: FromConfig,
				Description: "comma-separated namespaces whose pods may reach tenant pods, besides the Gateway's.",
			},
			{
				Name: "RAILGRID_TENANT_NETWORK_POLICY_ALLOWED_CIDRS", Serve: true, Level: Optional, Source: FromConfig,
				Description: "comma-separated CIDRs admitted the same way.",
			},
			{
				Name: "RAILGRID_SANDBOX_RUNTIME_CLASS_NAME", Serve: true, Level: Optional, Source: FromUser,
				Description: "RuntimeClass sandbox workloads run with on the runtime cluster.",
			},
			{
				Name: "RAILGRID_DEFAULT_STORAGE_CLASS_NAME", Serve: true, Level: Optional, Source: FromUser,
				Description: "StorageClass of the volume claims of Instances made from now on, where a Template names none. Unset, the runtime cluster's default. The runtime cluster's kro must run with the CELOmitFunction feature gate, which the operator sets on a kro it manages. Do not unset it while Instances made with it exist.",
			},
			{
				Name: "RAILGRID_GATEWAY_BACKEND_HEALTH_CHECK", Serve: true, Level: Optional, Source: FromUser,
				Description: "how the Gateway's load balancer health-checks route backends: gke-tcp, or nothing.",
			},
			{
				Name: "KRO_NAMESPACE_PREFIX", Serve: true, Level: Optional, Source: FromUser, Default: "railgrid-tenants-",
				Description: "prefix of each tenant's namespace on the runtime cluster. Changing it on an installation with Instances orphans them.",
			},
			{
				Name: "RAILGRID_ACCESS_PROXY_IMAGE", Serve: true, Level: Optional, Source: FromUser,
				Description: "image of the access gate in front of a published app. Unset, the one published with the add-on's release.",
			},
			{
				Name: "RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE", Serve: true, Level: Optional, Source: FromOperator,
				Description: "certificate of the CA that issues the serving certificate of an Instance that serves an add-on to kcp, which kcp must trust for add-on endpoints. The operator keeps one per Platform (Secret <platform>-addon-endpoint-ca), name-constrained to the add-on domains, and adds it to kcp's trust bundle. Without it and its key no such Instance can run, and each says so.",
			},
			{
				Name: "RAILGRID_ADDON_ENDPOINT_CA_KEY_FILE", Serve: true, Level: Optional, Source: FromOperator,
				Description: "key of the CA in RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE.",
			},
			{
				Name: "RAILGRID_ACCESS_HUB_URL", Serve: true, Level: Optional, Source: FromUser,
				Description: "hub address the access gate signs a browser in at. Without it (or RAILGRID_HUB_URL) an Instance with access: private is AccessReady=False.",
			},
			{
				Name: "RAILGRID_HUB_URL", Serve: true, Level: Optional, Source: FromUser,
				Description: "what RAILGRID_ACCESS_HUB_URL falls back to.",
			},
			{
				Name: "RAILGRID_ACCESS_HUB_PUBLIC_URL", Serve: true, Level: Optional, Source: FromUser, Default: "the hub URL above",
				Description: "the browser's address of the hub, for the gate's redirects and the preview bridge's allowed origin.",
			},
			{
				Name: "RAILGRID_ACCESS_HUB_INSECURE", Serve: true, Level: Optional, Source: FromUser, Default: "false",
				Description: "true lets the gate reach the hub without verifying its certificate.",
			},
			{
				Name: "RAILGRID_PREVIEW_BRIDGE_ENABLED", Serve: true, Level: Optional, Source: FromUser, Default: "true",
				Description: "false turns the development-preview bridge off.",
			},
			{
				Name: ConsoleURLEnv, Serve: true, Level: Recommended, Source: FromOperator,
				Description: "the console's public address: the origin the development-preview bridge answers by default.",
			},
			{
				Name: "RAILGRID_PREVIEW_BRIDGE_PORTAL_ORIGINS", Serve: true, Level: Optional, Source: FromUser, Default: "the origin of " + ConsoleURLEnv + ", else of the hub's public URL",
				Description: "comma-separated portal origins the preview bridge answers.",
			},
		},
		Config: []ConfigKey{
			{Key: "seedTemplates", Env: "INFRASTRUCTURE_SKIP_SEED_TEMPLATES", Type: Bool, Negate: true},
			{Key: "codingSandboxEnabled", Env: "RAILGRID_CODING_SANDBOX_ENABLED", Type: Bool},
			{Key: "devImageUniversal", Env: "RAILGRID_DEV_IMAGE_UNIVERSAL", Type: String},
			{Key: "devAgentImage", Env: "RAILGRID_DEV_AGENT_IMAGE", Type: String},
			{Key: "tenantNetworkPolicyEnabled", Env: "RAILGRID_TENANT_NETWORK_POLICY_ENABLED", Type: Bool},
			{Key: "tenantNetworkPolicyAllowedNamespaces", Env: "RAILGRID_TENANT_NETWORK_POLICY_ALLOWED_NAMESPACES", Type: StringList},
			{Key: "tenantNetworkPolicyAllowedCIDRs", Env: "RAILGRID_TENANT_NETWORK_POLICY_ALLOWED_CIDRS", Type: StringList},
		},
	}
}

// ai is the workspace's model providers, models, skills and tool
// connections. It keeps nothing outside kcp: a provider's key is a Secret of
// the workspace, and the add-on has no database. The assistant store under
// pkg/addons/ai/assistant is a library the agents add-on opens on its own
// database.
func ai() Entry {
	return Entry{
		Name:      "ai",
		Component: "railgrid-ai",
		Port:      8085,
		Replicas: Replicas{
			Description: "safe: reconcilers are leader-elected and nothing is kept in a replica.",
		},
		Settings: []Setting{
			{
				Name: ConsoleURLEnv, Serve: true, Level: Recommended, Source: FromOperator,
				Description: "the console's public address, from which remote MCP OAuth callbacks return.",
			},
			{
				Name: "RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS", Serve: true, Level: Optional, Source: FromConfig, Default: "false",
				Description: "let model providers and MCP servers at loopback and private addresses be probed and called: a server inside the platform's network. Link-local is refused either way.",
			},
			{
				Name: "AI_SKIP_SEED_SKILLS", Init: true, Level: Optional, Source: FromConfig, Default: "false",
				Description: "true keeps init from writing the skills the add-on ships as the platform's SharedSkills (the flag form is --seed-skills=false).",
			},
		},
		Config: []ConfigKey{
			{Key: "allowPrivateEndpoints", Env: "RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS", Type: Bool},
			{Key: "seedSkills", Env: "AI_SKIP_SEED_SKILLS", Type: Bool, Negate: true},
		},
	}
}

// agents runs long-lived assistants. Webhooks and chat services post to it
// with no credential kcp knows, so besides its serving port it has a public
// listener that whoever installs it routes an address to.
func agents() Entry {
	settings := []Setting{
		{
			Name: "AGENTS_DATABASE_URL", Serve: true, Level: Recommended, Source: FromOperator, Secret: true,
			Description: "Postgres URL of the add-on's store and the assistant store. Unset, deliveries, memories and turns are kept in memory and lost on restart.",
		},
		{
			Name: "AGENTS_PUBLIC_ADDR", Serve: true, Level: Optional, Source: FromOperator, Default: ":8093",
			Description: "address of the public listener.",
		},
		{
			Name: "AGENTS_PUBLIC_URL", Serve: true, Level: Recommended, Source: FromConfig,
			Description: "address the public listener is reached at from outside. Unset, Webhooks and Channels get no URL and the Slack sign-in has no callback.",
		},
		{
			Name: "AGENTS_INBOUND_KEY", Serve: true, Level: Optional, Source: FromUser, Secret: true,
			Default:     "derived from the bytes of the server's kubeconfig file",
			Description: "key of the tokens in the public URLs. The default changes when the kubeconfig's bytes do, which changes every Webhook and Channel URL.",
		},
		{
			Name: "AGENTS_SLACK_OAUTH_CLIENT_ID", Serve: true, Level: Optional, Source: FromUser,
			Description: "a Slack app's client id; with the secret, a slack Channel connects by signing in.",
		},
		{
			Name: "AGENTS_SLACK_OAUTH_CLIENT_SECRET", Serve: true, Level: Optional, Source: FromUser, Secret: true,
			Description: "the Slack app's client secret.",
		},
		{
			Name: "AGENTS_BLOB_STORE", Serve: true, Level: Optional, Source: FromConfig, Default: "file",
			Description: "where the bytes of chat attachments are kept: file (one replica) or s3.",
		},
		{
			Name: "AGENTS_BLOB_DIR", Serve: true, Level: Recommended, Source: FromOperator, Default: "a directory under the temporary one",
			Description: "directory of the file blob store.",
		},
		{
			Name: "AGENTS_WORKSPACE_ROOT", Serve: true, Level: Recommended, Source: FromOperator, Default: "a directory under the temporary one",
			Description: "directory of the projects' working copies: a volume.",
		},
		{
			Name: ExternalURLEnv, Serve: true, Level: Recommended, Source: FromOperator,
			Description: "kcp's public address, as an edge reaches it: where a harness agent finds its own self-configuration tools. Unset, a harness gets none.",
		},
		{
			Name: ActionsExternalURLEnv, Serve: true, Level: Recommended, Source: FromOperator,
			Description: "kcp's public address, as an application a project generated reaches it from its sandbox on a runtime cluster to call its approved actions. An https URL. Unset, the application is told no address and cannot call them.",
		},
		{
			Name: "RAILGRID_AGENTS_PREVIEW_INSECURE_SKIP_TLS_VERIFY", Serve: true, Level: Optional, Source: FromConfig, Default: "false",
			Description: "true lets the preview probe accept a certificate it cannot verify: a runtime Gateway with a self-signed one. Otherwise a preview there is never reported ready.",
		},
		{
			Name: "RAILGRID_AGENTS_STUDIO_SEARCH_URL", Serve: true, Level: Optional, Source: FromConfig,
			Description: "the address of a SearXNG the operator runs, for web search. Unset, every Studio runs a search Instance of its own in its workspace.",
		},
		{
			Name: "RAILGRID_AGENTS_STUDIO_SEARCH_TOKEN", Serve: true, Level: Optional, Source: FromUser,
			Description: "a bearer token sent with every request to RAILGRID_AGENTS_STUDIO_SEARCH_URL, when that endpoint asks for one.",
		},
		{
			Name: "RAILGRID_AGENTS_STUDIO_BROWSER_URL", Serve: true, Level: Optional, Source: FromConfig,
			Description: "the MCP endpoint of a Playwright MCP browser the operator runs, for previews and agents' browsing. Unset, every Studio runs a browser Instance of its own in its workspace.",
		},
		{
			Name: "RAILGRID_AGENTS_STUDIO_BROWSER_TOKEN", Serve: true, Level: Optional, Source: FromUser,
			Description: "a bearer token sent with every request to RAILGRID_AGENTS_STUDIO_BROWSER_URL, when that endpoint asks for one.",
		},
	}
	return Entry{
		Name:      "agents",
		Component: "railgrid-agents",
		Port:      8089,
		Listeners: []Listener{{
			Name: "public", Port: 8093, Env: "AGENTS_PUBLIC_ADDR", AddrEnv: true, Scope: ScopePublic,
			URLEnv:      "AGENTS_PUBLIC_URL",
			Paths:       []string{"/webhooks/", "/channels/", "/oauth/callback"},
			Description: "webhook deliveries, chat services' events and the Slack sign-in callback, each carrying a token of its own. Plain HTTP.",
		}},
		Database: &Database{
			Env: "AGENTS_DATABASE_URL", Level: Recommended,
			Description: "memory notes, webhook deliveries, run inputs, and the assistant's sessions, turns, transcripts and approvals",
		},
		DataDirs: []DataDir{
			{Env: "AGENTS_BLOB_DIR", Subdir: "blobs", Durable: true, Description: "chat attachments of the file blob store"},
			// The bytes of what is not committed yet are only here: the
			// ledger on the Project names the paths, git has the rest. A
			// replica without them answers WorkspaceSourceUnavailable.
			{Env: "AGENTS_WORKSPACE_ROOT", Subdir: "workspaces", Durable: true, Shared: true, Description: "the projects' working copies"},
		},
		Replicas: Replicas{
			Needs: []EnvCondition{
				{Name: "AGENTS_DATABASE_URL", Reason: "without a database every replica keeps its own turns in memory"},
				{Name: "AGENTS_BLOB_STORE", Value: "s3", Reason: "the file blob store is one replica's disk"},
			},
			Description: "safe with a database, AGENTS_BLOB_STORE=s3 and a ReadWriteMany volume for the working copies: any replica runs the turns whose lease it holds; reconcilers and the Discord gateway are on the leader.",
		},
		Settings: append(settings, s3Settings("AGENTS")...),
		Config: append([]ConfigKey{
			{Key: "publicURL", Env: "AGENTS_PUBLIC_URL", Type: String},
			{Key: "blobStore", Env: "AGENTS_BLOB_STORE", Type: String, Enum: storeKinds},
			{Key: "previewInsecureSkipTLSVerify", Env: "RAILGRID_AGENTS_PREVIEW_INSECURE_SKIP_TLS_VERIFY", Type: Bool},
			{Key: "studioSearchURL", Env: "RAILGRID_AGENTS_STUDIO_SEARCH_URL", Type: String},
			{Key: "studioBrowserURL", Env: "RAILGRID_AGENTS_STUDIO_BROWSER_URL", Type: String},
		}, s3Config("AGENTS")...),
	}
}
