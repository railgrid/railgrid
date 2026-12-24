# Local dev loop: Dex, the portal dev server and the hub, as plain processes.
# Start it with `make tilt` (TILT_ARGS="..." for the options below): it creates
# the kro kind cluster first and runs Tilt against its context, since Tilt
# refuses local() under a kubectl context it does not know as a dev cluster.
#
#   tilt up                      hub with embedded kcp
#   tilt up -- --external-kcp    hub against a standalone kcp (also started here)
#
#   tilt up -- --addons=        none of the add-ons below (default: all)
#   tilt up -- --no-kro         no kro kind cluster for the infrastructure add-on
#   tilt up -- --switchboard=DIR  Switchboard from the checkout at DIR
#                               (default: the one found, see "Platform services";
#                               --switchboard=off for none)
#   tilt up -- --metering=DIR    contrib-metering from the checkout at DIR
#                               (default: the one found; --metering=off for none)
#   tilt up -- --addons-repo=DIR the add-ons under addons/ of the checkout at DIR
#                               (default: the one found, see "Add-ons of another
#                               repository"; --addons-repo=off for none)
#
# Two addresses: the console is the hub's public listener,
# https://console.127.0.0.1.sslip.io:8443/ (DEV_URL; open it and sign in as
# admin@example.com / password); kcp's API is
# https://api.127.0.0.1.sslip.io:6443 (API_URL): every /services path, the
# sign-in included, and what kubeconfigs point at.

config.define_bool('external-kcp')
config.define_string_list('addons')
config.define_bool('no-kro')
config.define_string('switchboard')
config.define_string('metering')
config.define_string('addons-repo')
cfg = config.parse()
external_kcp = cfg.get('external-kcp', False)
no_kro = cfg.get('no-kro', False)

dev_url = os.getenv('DEV_URL', 'https://console.127.0.0.1.sslip.io:8443')
api_url = os.getenv('API_URL', 'https://api.127.0.0.1.sslip.io:6443')
hub_web_port = os.getenv('HUB_WEB_PORT', '8443')
kcp_secure_port = os.getenv('KCP_SECURE_PORT', '6443')
kcp_data_dir = os.getenv('KCP_DATA_DIR', '.kcp')
portal_dev_url = os.getenv('PORTAL_DEV_URL', 'http://localhost:3000')
portal_mode = os.getenv('PORTAL_MODE', 'dev')
dev_apps_domain = os.getenv('DEV_APPS_DOMAIN', 'apps.127.0.0.1.sslip.io')
infra_app_public_port = os.getenv('INFRASTRUCTURE_APP_PUBLIC_PORT', '10443')
infra_hub_public_url = os.getenv('INFRASTRUCTURE_ACCESS_HUB_PUBLIC_URL', api_url)
infra_hub_url = os.getenv('INFRASTRUCTURE_ACCESS_HUB_URL', 'https://host.docker.internal:' + kcp_secure_port)
infra_dev_agent_image = os.getenv('INFRASTRUCTURE_DEV_AGENT_IMAGE', 'local')
infra_addon_dev_image = os.getenv('INFRASTRUCTURE_ADDON_DEV_IMAGE', 'local')
infra_access_proxy_image = os.getenv('INFRASTRUCTURE_ACCESS_PROXY_IMAGE', 'local')

infra_args = []
if not no_kro:
    infra_args = [
        'INFRASTRUCTURE_KRO_KUBECONFIG=%s/kro-kind.kubeconfig' % kcp_data_dir,
        'INFRASTRUCTURE_APP_BASE_DOMAIN=%s' % dev_apps_domain,
        'INFRASTRUCTURE_GATEWAY_NAME=railgrid-apps',
        'INFRASTRUCTURE_GATEWAY_NAMESPACE=envoy-gateway-system',
        'INFRASTRUCTURE_ACCESS_HUB_PUBLIC_URL=%s' % infra_hub_public_url,
        'INFRASTRUCTURE_ACCESS_HUB_URL=%s' % infra_hub_url,
        'INFRASTRUCTURE_ACCESS_HUB_INSECURE=true',
        'INFRASTRUCTURE_DEV_AGENT_IMAGE=%s' % infra_dev_agent_image,
        'INFRASTRUCTURE_ACCESS_PROXY_IMAGE=%s' % infra_access_proxy_image,
        'INFRASTRUCTURE_APP_PUBLIC_PORT=%s' % (infra_app_public_port if infra_app_public_port and infra_app_public_port != 'none' else ''),
        'INFRASTRUCTURE_ADDON_DEV_IMAGE=%s' % (infra_addon_dev_image if infra_addon_dev_image and infra_addon_dev_image != 'off' else ''),
    ]

# Every resource sets allow_parallel: Tilt otherwise runs local resources one
# at a time, and the hub would queue behind an add-on's build.
def ready(url):
    return probe(period_secs = 2, exec = exec_action(['curl', '-fsk', url]))

local_resource(
    'dex',
    serve_cmd = 'make run-dex',
    deps = ['hack/dex', 'hack/dev/dex-config.yaml'],
    readiness_probe = ready('https://localhost:5554/dex/healthz'),
    allow_parallel = True,
    labels = ['railgrid'],
)

# Postgres for the AI add-on's assistant store; its data is in .kcp/postgres.
# The probe goes over TCP: during first-start initialization Postgres runs a
# temporary server on the Unix socket only.
local_resource(
    'postgres',
    serve_cmd = 'make run-postgres',
    readiness_probe = probe(period_secs = 2, exec = exec_action(
        ['docker', 'exec', 'railgrid-postgres', 'pg_isready', '-h', '127.0.0.1', '-U', 'railgrid', '-d', 'railgrid'])),
    allow_parallel = True,
    labels = ['railgrid'],
)

if portal_mode == 'preview':
    local_resource(
        'portal',
        serve_cmd = 'make preview-portal',
        deps = ['portal/src', 'portal/index.html', 'portal/package.json', 'portal/vite.config.ts'],
        ignore = ['portal/dist', 'portal/node_modules'],
        readiness_probe = ready(portal_dev_url + '/'),
        allow_parallel = True,
        labels = ['railgrid'],
    )
else:
    local_resource(
        'portal',
        serve_cmd = 'make dev-portal',
        readiness_probe = ready(portal_dev_url + '/'),
        allow_parallel = True,
        labels = ['railgrid'],
    )

hub_deps = ['dex']

# Metering (see "Platform services") configures kcp itself, so what it needs
# is written before the hub starts embedded kcp. It runs when its checkout is
# found: --metering=DIR, else METERING_DIR, else a directory
# `contrib-metering` beside this checkout or beside the checkout this worktree
# is kept in; --metering=off for none. A standalone kcp (--external-kcp) is
# not given the configuration: metering then counts and enforces nothing.
def metering_dir():
    asked = cfg.get('metering', '')
    if asked == 'off':
        return ''
    candidates = [asked, os.getenv('METERING_DIR', '')]
    directory = config.main_dir
    for _ in range(5):
        directory = os.path.dirname(directory)
        candidates.append(os.path.join(directory, 'contrib-metering'))
    for candidate in candidates:
        if candidate and os.path.exists(os.path.join(candidate, 'cmd', 'metering', 'main.go')):
            return os.path.abspath(candidate)
    if asked:
        fail('no contrib-metering checkout at %s' % asked)
    return ''

metering = metering_dir()
if metering:
    local_resource(
        'metering-config',
        cmd = 'make metering-dev-config',
        deps = ['hack/dev/metering.sh'],
        allow_parallel = True,
        labels = ['services'],
    )
    hub_deps.append('metering-config')

# Add-ons of another repository (see below, after the add-ons of this one)
# run as core add-ons, and the hub keeps a workspace for a core add-on only if
# it is started knowing its name. So they are found before the hub: the
# checkout is --addons-repo=DIR, else ADDONS_REPO_DIR, else a directory
# `providers` beside this checkout or beside the checkout this worktree is
# kept in, and its add-ons are the directories under addons/ with a main.go.
# A checkout on a branch without addons/ has none, and nothing is added.
def addons_repo():
    asked = cfg.get('addons-repo', '')
    if asked == 'off':
        return '', []
    candidates = [asked, os.getenv('ADDONS_REPO_DIR', '')]
    directory = config.main_dir
    for _ in range(5):
        directory = os.path.dirname(directory)
        candidates.append(os.path.join(directory, 'providers'))
    for candidate in candidates:
        if candidate and os.path.exists(os.path.join(candidate, 'addons')):
            found = os.path.abspath(candidate)
            mains = str(local('ls %s/addons/*/main.go 2>/dev/null || true' % shlex.quote(found), quiet = True, echo_off = True)).split()
            return found, sorted([os.path.basename(os.path.dirname(m)) for m in mains])
    if asked:
        fail('no checkout with add-ons (addons/<name>/main.go) at %s' % asked)
    return '', []

addons_repo_dir, repo_addons = addons_repo()
hub_args = ' EXTRA_CORE_ADDONS=' + ','.join(repo_addons) if repo_addons else ''

if external_kcp:
    local_resource(
        'kcp',
        serve_cmd = 'make run-kcp',
        readiness_probe = ready('https://localhost:6443/readyz'),
        allow_parallel = True,
        labels = ['railgrid'],
    )
    hub_deps.append('kcp')

# The make target rebuilds the binary, so a Go change restarts the hub on new
# code. Add-ons are not part of it.
local_resource(
    'hub',
    serve_cmd = ('make run-hub-external' if external_kcp else 'make run-hub-oidc') + hub_args,
    deps = ['cmd', 'pkg', 'apis', 'config', 'go.mod'],
    # The command line is not part of the hub either: editing it must not
    # restart kcp under everyone.
    ignore = ['pkg/addons', 'pkg/cli', 'cmd/railgrid'],
    resource_deps = hub_deps,
    # The console's listener answers once kcp is up and the hub is serving.
    readiness_probe = ready('https://localhost:%s/readyz' % hub_web_port),
    links = [dev_url + '/'],
    allow_parallel = True,
    labels = ['railgrid'],
)

# --- Add-ons ---
#
# An add-on is its own process beside the hub. The ones here are core add-ons:
# the hub keeps one workspace for each (CORE_ADDONS in the Makefile), shared by
# every organization. Each gets two resources: `<name>-init`, which installs
# the add-on into that workspace as kcp's admin and binds it in the dev user's
# workspaces, and `<name>`, its server. The init is idempotent; trigger it
# again to bind a workspace created since.
#
# To add one: an entry here, its name in CORE_ADDONS, and `<name>-dev-init`
# and `run-<name>` in the Makefile.
#
# Edges also has edges to try it with, under "edges". They start when you
# click them: each creates its edge in the dev user's workspace as the dev
# user would in the portal, starts something to connect (a kind cluster, an
# sshd in a container; edge-macos connects this Mac itself) and runs a real
# agent for it on this machine.
ADDONS = {
    'edges': {
        # The micro-frontend is built from the console's UI kit too. What
        # the build writes is not a reason to build again.
        'deps': ['pkg/addons/edges', 'pkg/addons/sdk', 'portal/src/portalkit', 'portal/src/addons'],
        'ignore': ['pkg/addons/edges/portal/dist', 'pkg/addons/edges/portal/node_modules'],
        'readyz': 'https://localhost:8088/readyz',
    },
    'code': {
        'deps': ['pkg/addons/code', 'pkg/addons/sdk', 'portal/src/portalkit', 'portal/src/addons'],
        'ignore': ['pkg/addons/code/portal/dist', 'pkg/addons/code/portal/node_modules', 'pkg/addons/code/.env'],
        'readyz': 'https://localhost:8083/readyz',
    },
    'infrastructure': {
        'deps': ['pkg/addons/infrastructure', 'pkg/addons/sdk', 'portal/src/portalkit', 'portal/src/addons', 'deploy/Dockerfile.addon-dev'],
        'ignore': ['pkg/addons/infrastructure/portal/dist', 'pkg/addons/infrastructure/portal/node_modules'],
        'readyz': 'https://localhost:8084/readyz',
        # Instances run on the kro kind cluster below (--no-kro: none, and
        # every verb answers 503), and their apps are served by its Gateway
        # (dev-kro-up, the Makefile's DEV_APPS_*).
        'args': ' '.join(infra_args),
        'resource_deps': [] if no_kro else ['kro'],
    },
    'ai': {
        'deps': ['pkg/addons/ai', 'pkg/addons/sdk', 'portal/src/portalkit', 'portal/src/addons'],
        'ignore': ['pkg/addons/ai/portal/dist', 'pkg/addons/ai/portal/node_modules'],
        'readyz': 'https://localhost:8085/readyz',
    },
    # Unified Agents (consolidated Studio + Projects + Agents engine). It
    # optionally claims ai, edges, infrastructure, and code, and keeps its
    # turns, workspaces, and records in dev Postgres and disk.
    'agents': {
        'deps': ['pkg/addons/agents', 'pkg/addons/apps', 'pkg/addons/sdk', 'pkg/addons/ai/assistant', 'portal/src/portalkit', 'portal/src/agentkit', 'portal/src/addons'],
        'ignore': ['pkg/addons/agents/portal/dist', 'pkg/addons/agents/portal/node_modules'],
        'readyz': 'https://localhost:8089/readyz',
        'requires': ['ai', 'edges', 'infrastructure', 'code'],
        'resource_deps': ['postgres'],
    },
}

DEFAULT_ADDONS = ['edges', 'code', 'infrastructure', 'ai', 'agents']

addons = [a for a in cfg.get('addons', DEFAULT_ADDONS) if a]

# --- kro ---
#
# The cluster the infrastructure add-on runs Instances on: a kind cluster
# (railgrid-kro) with upstream kro and an Envoy Gateway, its kubeconfig in
# .kcp/kro-kind.kubeconfig. It stays when Tilt stops; `make dev-kro-down`
# deletes it. `kro-apps` forwards the Gateway to localhost:10443, where an
# Instance's app answers as https://<host>.apps.127.0.0.1.sslip.io:10443
# (self-signed).
if 'infrastructure' in addons and not no_kro:
    local_resource(
        'kro',
        cmd = 'make dev-kro-up',
        deps = ['hack/dev/kind.sh', 'hack/dev/gateway.sh'],
        allow_parallel = True,
        labels = ['addons'],
    )
    local_resource(
        'kro-apps',
        serve_cmd = 'make dev-kro-apps',
        resource_deps = ['kro'],
        allow_parallel = True,
        labels = ['addons'],
    )

for name in addons:
    if name not in ADDONS:
        fail('unknown add-on %s, have: %s' % (name, ', '.join(ADDONS.keys())))
    addon = ADDONS[name]
    # The add-ons it requires (Addon spec.requires): their init before its
    # own, their servers before its server.
    requires = [r for r in addon.get('requires', []) if r in addons]
    local_resource(
        name + '-init',
        cmd = 'make %s-dev-init' % name,
        resource_deps = ['hub'] + [r + '-init' for r in requires],
        allow_parallel = True,
        labels = ['addons'],
    )
    local_resource(
        name,
        serve_cmd = ('make run-%s %s' % (name, addon.get('args', ''))).strip(),
        deps = addon['deps'],
        ignore = addon.get('ignore', []),
        resource_deps = [name + '-init'] + addon.get('resource_deps', []) + requires,
        readiness_probe = ready(addon['readyz']),
        allow_parallel = True,
        labels = ['addons'],
    )

# --- Add-ons of another repository ---
#
# The add-ons found above (addons_repo), each made from the scaffold in a
# directory of its own: railgrid/providers keeps the private ones so. They run
# as the add-ons of this repository do, with the same two resources:
# `<name>-init` builds the add-on, installs it into its core add-on workspace
# as kcp's admin and binds it in the dev user's workspaces, and `<name>` is
# its server, running as the identity the install made for it. Each gets the
# next port from 8190.
#
# What an add-on requires is read from its source (`Addon: "<name>"` in an
# addon.Use): those inits run before its own, whether the required add-on is
# one of this repository or of that one. A required add-on that is not
# running here (--addons=) fails the init, which says so.
def repo_addon_requires(name):
    source = os.path.join(addons_repo_dir, 'addons', name)
    found = str(local(
        "grep -rhoE --include='*.go' --exclude-dir=portal 'Addon:[[:space:]]*\"[a-z0-9-]+\"' %s | cut -d'\"' -f2 | sort -u || true" % shlex.quote(source),
        quiet = True, echo_off = True)).split()
    return [r for r in found if r != name and (r in addons or r in repo_addons)]

for index, name in enumerate(repo_addons):
    if name in ADDONS:
        fail('%s/addons/%s is named like an add-on of this repository' % (addons_repo_dir, name))
    source = os.path.join(addons_repo_dir, 'addons', name)
    args = 'REPO_ADDON=%s REPO_ADDON_PORT=%d ADDONS_REPO_DIR=%s' % (name, 8190 + index, shlex.quote(addons_repo_dir))
    requires = repo_addon_requires(name)
    local_resource(
        name + '-init',
        cmd = 'make repo-addon-dev-init ' + args,
        resource_deps = ['hub'] + [r + '-init' for r in requires],
        allow_parallel = True,
        labels = ['addons'],
    )
    # What an add-on's pod has beside its server (the PlatformAddon's
    # spec.sidecars) it says for the dev loop in dev/tilt.json:
    #
    #   {"sidecars": [{"name": "browser", "image": "...", "args": [],
    #                  "ports": ["9339:9222"], "env": {"FOO": "bar"},
    #                  "mounts": ["dev/init:/docker-entrypoint-initdb.d:ro"]}],
    #    "env": {"MY_BROWSER_URL": "http://127.0.0.1:9339"}}
    #
    # Each sidecar runs as a container of its own, `<name>-<sidecar>`, with its
    # ports published on localhost only ("host:container"), optional env vars,
    # and optional bind mounts (relative host paths resolve against the add-on
    # directory). env at the top level is added to the server's environment.
    dev = read_json(os.path.join(source, 'dev', 'tilt.json'), default = {})
    sidecars = []
    for sidecar in dev.get('sidecars', []):
        resource = '%s-%s' % (name, sidecar['name'])
        container = 'railgrid-dev-' + resource
        publish = ' '.join(['-p 127.0.0.1:' + port for port in sidecar.get('ports', [])])
        sidecar_env = ' '.join(['-e ' + shlex.quote('%s=%s' % (k, str(v))) for k, v in sorted(sidecar.get('env', {}).items())])
        sidecar_deps = [os.path.join(source, 'dev', 'tilt.json')]
        mount_flags = []
        for mount in sidecar.get('mounts', []):
            parts = str(mount).split(':')
            host_path = parts[0] if parts[0].startswith('/') else os.path.abspath(os.path.join(source, parts[0]))
            sidecar_deps.append(host_path)
            parts[0] = host_path
            mount_flags.append('-v ' + shlex.quote(':'.join(parts)))
        mounts = ' '.join(mount_flags)
        local_resource(
            resource,
            serve_cmd = 'docker rm -f %s >/dev/null 2>&1; exec docker run --rm --name %s %s %s %s %s %s' % (
                container, container, publish, sidecar_env, mounts, shlex.quote(sidecar['image']),
                ' '.join([shlex.quote(arg) for arg in sidecar.get('args', [])])),
            deps = sidecar_deps,
            allow_parallel = True,
            labels = ['addons'],
        )
        sidecars.append(resource)
    local_resource(
        name,
        serve_cmd = 'make run-repo-addon ' + args,
        serve_env = {k: str(v) for k, v in dev.get('env', {}).items()},
        deps = [source],
        ignore = [os.path.join(source, d) for d in ['bin', 'portal/dist', 'portal/node_modules']],
        resource_deps = [name + '-init', 'postgres'] + requires + sidecars,
        readiness_probe = ready('https://localhost:%d/readyz' % (8190 + index)),
        allow_parallel = True,
        labels = ['addons'],
    )

# --- Platform services ---
#
# A platform service is not an add-on: it is in no catalog and nobody binds
# it. It has a workspace of its own (a SystemWorkspace) and reaches every team
# workspace through a WorkspaceSeed. Switchboard is one, a model gateway from
# a repository of its own; with it running, every workspace that binds the AI
# add-on has a model provider and a default model without a key of its own.
#
# It runs when its checkout is found: --switchboard=DIR, else SWITCHBOARD_DIR,
# else a directory `switchboard` beside this checkout or beside the checkout
# this worktree is kept in. `switchboard-init` creates the workspace, runs
# Switchboard's own installer in it and writes the seed; `switchboard` is the
# program, on localhost:8096. Its upstream is a stand-in that answers every
# chat with one line unless SWITCHBOARD_UPSTREAM_KEY (an OpenRouter key, or
# another upstream's with SWITCHBOARD_UPSTREAM_URL and _MODEL) is in .env or
# in the environment Tilt was started in.
def switchboard_dir():
    asked = cfg.get('switchboard', '')
    if asked == 'off':
        return ''
    candidates = [asked, os.getenv('SWITCHBOARD_DIR', '')]
    # Beside this checkout, or beside one it is nested in: a git worktree
    # kept under the main checkout's .git directory.
    directory = config.main_dir
    for _ in range(5):
        directory = os.path.dirname(directory)
        candidates.append(os.path.join(directory, 'switchboard'))
    for candidate in candidates:
        if candidate and os.path.exists(os.path.join(candidate, 'cmd', 'switchboard', 'main.go')):
            return os.path.abspath(candidate)
    if asked:
        fail('no Switchboard checkout at %s' % asked)
    return ''

switchboard = switchboard_dir()
if switchboard:
    local_resource(
        'switchboard-init',
        cmd = 'make switchboard-dev-init SWITCHBOARD_DIR=' + switchboard,
        deps = ['hack/dev/switchboard.sh', '.env'],
        resource_deps = ['hub'],
        allow_parallel = True,
        labels = ['services'],
    )
    local_resource(
        'switchboard',
        serve_cmd = 'make run-switchboard SWITCHBOARD_DIR=' + switchboard,
        deps = [os.path.join(switchboard, d) for d in ['cmd', 'internal', 'pkg', 'apis', 'config']] + ['hack/dev/switchboard.sh', 'hack/dev/switchboard-standin.py', '.env'],
        resource_deps = ['switchboard-init'],
        readiness_probe = ready('http://localhost:8097/readyz'),
        allow_parallel = True,
        labels = ['services'],
    )

# Metering: `metering-config` ran before the hub (above). `metering-init`
# creates the workspace, runs contrib-metering's own init in it and applies
# the development plans; `metering` is its controller (localhost:8104, also
# the operator portal), enforcement webhook and audit sink.
if metering:
    local_resource(
        'metering-init',
        cmd = 'make metering-dev-init METERING_DIR=' + metering,
        deps = ['hack/dev/metering.sh', 'hack/dev/metering-plans.yaml', '.env'],
        resource_deps = ['hub'],
        allow_parallel = True,
        labels = ['services'],
    )
    local_resource(
        'metering',
        serve_cmd = 'make run-metering METERING_DIR=' + metering,
        deps = [os.path.join(metering, d) for d in ['cmd', 'internal', 'pkg', 'sdk', 'config']] + ['hack/dev/metering.sh', '.env'],
        resource_deps = ['metering-init'],
        readiness_probe = ready('http://localhost:8104/readyz'),
        allow_parallel = True,
        labels = ['services'],
    )

    # Stripe's events, forwarded to the hub's webhook relay, when billing is
    # configured (METERING_STRIPE_API_KEY in .env, docs/billing.md) and the
    # Stripe CLI is installed. Without it a payment is still picked up, by the
    # one-minute resync.
    stripe_key = [line for line in str(read_file('.env', default = '')).splitlines() if line.startswith('METERING_STRIPE_API_KEY=') and len(line) > len('METERING_STRIPE_API_KEY=')]
    if stripe_key and str(local('command -v stripe || true', quiet = True, echo_off = True)).strip():
        local_resource(
            'metering-stripe',
            serve_cmd = 'make metering-dev-stripe-listen',
            deps = ['.env'],
            resource_deps = ['hub'],
            allow_parallel = True,
            labels = ['services'],
        )

# --- Edges ---
if 'edges' in addons:
    for edge in ['kubernetes', 'server', 'macos']:
        local_resource(
            'edge-' + edge,
            cmd = 'make dev-edge-create EDGE=' + edge,
            serve_cmd = 'make dev-edge-run EDGE=' + edge,
            deps = ['pkg/addons/edges/agent', 'pkg/addons/edges/agentapi', 'pkg/addons/edges/cmd/agent'],
            resource_deps = ['edges'],
            trigger_mode = TRIGGER_MODE_MANUAL,
            auto_init = False,
            allow_parallel = True,
            labels = ['edges'],
        )
