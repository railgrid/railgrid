# Local dev loop: Dex, the portal dev server and the hub, as plain processes.
#
#   tilt up                      hub with embedded kcp
#   tilt up -- --external-kcp    hub against a standalone kcp (also started here)
#
#   tilt up -- --addons=        none of the add-ons below (default: all)
#   tilt up -- --no-kro         no kro kind cluster for the infrastructure add-on
#
# kcp is the entry point. Open
# https://console.127.0.0.1.sslip.io:6443/services/portal/ and sign in as
# admin@example.com / password.

config.define_bool('external-kcp')
config.define_string_list('addons')
config.define_bool('no-kro')
cfg = config.parse()
external_kcp = cfg.get('external-kcp', False)
no_kro = cfg.get('no-kro', False)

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

local_resource(
    'portal',
    serve_cmd = 'make dev-portal',
    readiness_probe = ready('http://localhost:3000/services/portal/'),
    allow_parallel = True,
    labels = ['railgrid'],
)

hub_deps = ['dex']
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
    serve_cmd = 'make run-hub-external' if external_kcp else 'make run-hub-oidc',
    deps = ['cmd', 'pkg', 'apis', 'config', 'go.mod'],
    # The command line is not part of the hub either: editing it must not
    # restart kcp under everyone.
    ignore = ['pkg/addons', 'pkg/cli', 'cmd/railgrid'],
    resource_deps = hub_deps,
    readiness_probe = ready('https://localhost:9443/readyz'),
    links = ['https://console.127.0.0.1.sslip.io:6443/services/portal/'],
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
# Edges also has two edges to try it with, under "edges". They start when you
# click them: each creates its edge in the dev user's workspace as the dev
# user would in the portal, starts something to connect (a kind cluster, an
# sshd in a container) and runs a real agent for it on this machine.
ADDONS = {
    'edges': {
        # The micro-frontend is built from the console's UI kit too. What
        # the build writes is not a reason to build again.
        'deps': ['pkg/addons/edges', 'pkg/addons/sdk', 'portal/src/portalkit', 'portal/src/addons'],
        'ignore': ['pkg/addons/edges/portal/dist', 'pkg/addons/edges/portal/node_modules'],
        'readyz': 'http://localhost:8088/readyz',
    },
    'code': {
        'deps': ['pkg/addons/code', 'pkg/addons/sdk', 'portal/src/portalkit', 'portal/src/addons'],
        'ignore': ['pkg/addons/code/portal/dist', 'pkg/addons/code/portal/node_modules', 'pkg/addons/code/.env'],
        'readyz': 'http://localhost:8083/readyz',
    },
    'infrastructure': {
        'deps': ['pkg/addons/infrastructure', 'pkg/addons/sdk', 'portal/src/portalkit', 'portal/src/addons'],
        'ignore': ['pkg/addons/infrastructure/portal/dist', 'pkg/addons/infrastructure/portal/node_modules'],
        'readyz': 'http://localhost:8084/readyz',
        # Instances run on the kro kind cluster below (--no-kro: none, and
        # every verb answers 503), and their apps are served by its Gateway
        # (dev-kro-up, the Makefile's DEV_APPS_*).
        'args': '' if no_kro else ' '.join([
            'INFRASTRUCTURE_KRO_KUBECONFIG=.kcp/kro-kind.kubeconfig',
            'INFRASTRUCTURE_APP_BASE_DOMAIN=apps.127.0.0.1.sslip.io',
            'INFRASTRUCTURE_GATEWAY_NAME=railgrid-apps',
            'INFRASTRUCTURE_GATEWAY_NAMESPACE=envoy-gateway-system',
            'INFRASTRUCTURE_APP_PUBLIC_PORT=10443',
        ]),
        'resource_deps': [] if no_kro else ['kro'],
    },
}

addons = [a for a in cfg.get('addons', ADDONS.keys()) if a]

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
    local_resource(
        name + '-init',
        cmd = 'make %s-dev-init' % name,
        resource_deps = ['hub'],
        allow_parallel = True,
        labels = ['addons'],
    )
    local_resource(
        name,
        serve_cmd = ('make run-%s %s' % (name, addon.get('args', ''))).strip(),
        deps = addon['deps'],
        ignore = addon.get('ignore', []),
        resource_deps = [name + '-init'] + addon.get('resource_deps', []),
        readiness_probe = ready(addon['readyz']),
        allow_parallel = True,
        labels = ['addons'],
    )

# --- Edges ---
if 'edges' in addons:
    for edge in ['kubernetes', 'server']:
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
