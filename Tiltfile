# Local dev loop: Dex, the portal dev server and the hub, as plain processes.
#
#   tilt up                      hub with embedded kcp
#   tilt up -- --external-kcp    hub against a standalone kcp (also started here)
#
# kcp is the entry point. Open
# https://console.127.0.0.1.sslip.io:6443/services/portal/ and sign in as
# admin@example.com / password.

config.define_bool('external-kcp')
external_kcp = config.parse().get('external-kcp', False)

def ready(url):
    return probe(period_secs = 2, exec = exec_action(['curl', '-fsk', url]))

local_resource(
    'dex',
    serve_cmd = 'make run-dex',
    deps = ['hack/dex', 'hack/dev/dex-config.yaml'],
    readiness_probe = ready('https://localhost:5554/dex/healthz'),
)

local_resource(
    'portal',
    serve_cmd = 'make dev-portal',
    readiness_probe = ready('http://localhost:3000/services/portal/'),
)

hub_deps = ['dex']
if external_kcp:
    local_resource(
        'kcp',
        serve_cmd = 'make run-kcp',
        readiness_probe = ready('https://localhost:6443/readyz'),
    )
    hub_deps.append('kcp')

# The make target rebuilds the binary, so a Go change restarts the hub on new code.
local_resource(
    'hub',
    serve_cmd = 'make run-hub-external' if external_kcp else 'make run-hub-oidc',
    deps = ['cmd', 'pkg', 'apis', 'config', 'go.mod'],
    resource_deps = hub_deps,
    readiness_probe = ready('https://localhost:9443/readyz'),
    links = ['https://console.127.0.0.1.sslip.io:6443/services/portal/'],
)
