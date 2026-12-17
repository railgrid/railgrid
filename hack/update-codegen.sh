#!/usr/bin/env bash

set -o errexit
set -o nounset
set -o pipefail
set -o xtrace

if [[ -z "${CONTROLLER_GEN:-}" ]]; then
    echo "You must either set CONTROLLER_GEN to the path to controller-gen or invoke via make"
    exit 1
fi

if [[ -z "${KCP_APIGEN_GEN:-}" ]]; then
    echo "You must either set KCP_APIGEN_GEN to the path to apigen or invoke via make"
    exit 1
fi

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

# 1. Deepcopy methods (zz_generated.deepcopy.go) for every package under apis/.
echo "Generating deepcopy methods with controller-gen..."
(
    cd "${REPO_ROOT}/apis"
    "${REPO_ROOT}/${CONTROLLER_GEN}" object paths="./..."
)

# 2. CRDs from the Go types. They are only the input for apigen: the hub
#    serves these APIs through kcp APIExports and never installs CRDs.
echo "Generating CRDs with controller-gen..."
rm -rf "${REPO_ROOT}/config/crds"
(
    cd "${REPO_ROOT}/apis"
    "${REPO_ROOT}/${CONTROLLER_GEN}" crd paths="./..." \
        output:crd:artifacts:config="${REPO_ROOT}/config/crds"
)

# Token is served only by the tenancy virtual workspace: it is a
# ServiceAccount, its token Secret and its binding in the workspace. It is
# never stored, so it must not become an APIResourceSchema in the export.
rm -f "${REPO_ROOT}/config/crds/tenants.railgrid.ai_tokens.yaml"
# AddonBinding likewise: the extensions virtual workspace maps it onto the kcp
# APIBinding in the workspace.
rm -f "${REPO_ROOT}/config/crds/extensions.railgrid.ai_addonbindings.yaml"
# Request likewise: the extensions virtual workspace serves an add-on
# workspace's stored tenancy Workspace as its Request.
rm -f "${REPO_ROOT}/config/crds/extensions.railgrid.ai_requests.yaml"

# The operator's kinds (apis/operator) are CRDs of the hosting cluster, which
# its chart installs. They are moved out before apigen reads config/crds: they
# are never served through kcp, so they must not become APIResourceSchemas or
# enter an APIExport.
rm -rf "${REPO_ROOT}/config/operator/crds"
mkdir -p "${REPO_ROOT}/config/operator/crds"
mv "${REPO_ROOT}"/config/crds/operator.railgrid.ai_*.yaml "${REPO_ROOT}/config/operator/crds/"

# 3. kcp APIResourceSchemas and APIExports from the CRDs. Goes through
#    hack/apigen.sh, not apigen directly: a changed schema must get a NEW name
#    because APIResourceSchemas are immutable in kcp (see that script's header).
echo "Generating kcp APIResourceSchemas with apigen..."
(
    cd "${REPO_ROOT}"
    "${REPO_ROOT}/hack/apigen.sh" \
        --input-dir "${REPO_ROOT}/config/crds" \
        --output-dir "${REPO_ROOT}/config/kcp"
)

# AddonRequest is of the extensions.railgrid.ai group, but it is made in team
# workspaces, which do not bind the extensions.railgrid.ai export (add-on
# workspaces do): it is served by the hub's own export below, which every team
# workspace binds. apigen puts it into the group's export; it is taken out
# of there.
ADDONREQUESTS_SCHEMA="$(grep -m1 '^  name: v[0-9]' "${REPO_ROOT}/config/kcp/apiresourceschema-addonrequests.extensions.railgrid.ai.yaml" | awk '{print $2}')"
awk '
    function flush() { if (buf != "" && !drop) printf "%s", buf; buf = ""; drop = 0 }
    /^  - / { flush(); item = 1 }
    item && /^    name: addonrequests$/ { drop = 1 }
    /^[^ ]/ || /^  [^ -]/ { flush(); item = 0; print; next }
    item { buf = buf $0 "\n"; next }
    { print }
    END { flush() }
' "${REPO_ROOT}/config/kcp/apiexport-extensions.railgrid.ai.yaml" > "${REPO_ROOT}/config/kcp/apiexport-extensions.railgrid.ai.yaml.tmp"
mv "${REPO_ROOT}/config/kcp/apiexport-extensions.railgrid.ai.yaml.tmp" "${REPO_ROOT}/config/kcp/apiexport-extensions.railgrid.ai.yaml"

# The hub's own export. Every team and add-on workspace binds it: its claims
# are what let the hub watch each workspace's APIBindings, the APIExports of
# each add-on workspace and the Token ServiceAccounts through the export's
# virtual workspace, and it serves
# AddonRequest, the one kind a team workspace's admins write for the hub.
# apigen writes no export for it (and prunes it), so it is written here.
cat > "${REPO_ROOT}/config/kcp/apiexport-hub.railgrid.ai.yaml" <<EOF
apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: hub.railgrid.ai
spec:
  resources:
  - group: extensions.railgrid.ai
    name: addonrequests
    schema: ${ADDONREQUESTS_SCHEMA}
    storage:
      crd: {}
  permissionClaims:
  - group: apis.kcp.io
    resource: apibindings
    verbs:
    - get
    - list
    - watch
  - group: apis.kcp.io
    resource: apiexports
    verbs:
    - get
    - list
    - watch
  - resource: serviceaccounts
    verbs:
    - get
    - list
    - watch
    defaultSelector:
      matchLabels:
        tenants.railgrid.ai/token: "true"
status: {}
EOF

# 4. Typed clientset (and its fake) for the API types marked +genclient.
#    client-gen is run from go.mod (see hack/tools.go) so the generated code
#    matches the client-go this module builds against.
echo "Generating clientset with client-gen..."
(
    cd "${REPO_ROOT}"
    rm -rf pkg/client/clientset
    go run k8s.io/code-generator/cmd/client-gen \
        --go-header-file hack/boilerplate/boilerplate.go.txt \
        --output-dir pkg/client/clientset \
        --output-pkg github.com/railgrid/railgrid/pkg/client/clientset \
        --clientset-name versioned \
        --input-base "" \
        --input github.com/railgrid/railgrid/apis/tenancy/v1alpha1 \
        --input github.com/railgrid/railgrid/apis/extensions/v1alpha1 \
        --input github.com/railgrid/railgrid/apis/management/v1alpha1 \
        --plural-exceptions UserMembershipIndex:UserMembershipIndices
)

# 5. OpenAPI definitions for the kinds the virtual workspaces serve.
#    An API server will not install a group without them.
echo "Generating OpenAPI definitions with openapi-gen..."
(
    cd "${REPO_ROOT}"
    rm -rf pkg/openapi
    go run k8s.io/kube-openapi/cmd/openapi-gen \
        --go-header-file hack/boilerplate/boilerplate.go.txt \
        --output-dir pkg/openapi \
        --output-pkg github.com/railgrid/railgrid/pkg/openapi \
        --output-file zz_generated.openapi.go \
        --report-filename /dev/null \
        github.com/railgrid/railgrid/apis/tenancy/v1alpha1 \
        github.com/railgrid/railgrid/apis/extensions/v1alpha1 \
        github.com/railgrid/railgrid/apis/management/v1alpha1 \
        k8s.io/apimachinery/pkg/apis/meta/v1 \
        k8s.io/apimachinery/pkg/runtime \
        k8s.io/apimachinery/pkg/version
)

# 6. The add-ons (pkg/addons/<name>). Each one's API is generated the same
#    way, into the files its binary embeds and `init` applies.
for ADDON in edges code infrastructure ai agents; do
    echo "Generating the ${ADDON} add-on API..."
    DIR="${REPO_ROOT}/pkg/addons/${ADDON}"
    # The API group is the one the add-on's types declare.
    GROUP="$(sed -n 's|^// +groupName=||p' "${DIR}/apis/v1alpha1/doc.go")"
    CRDS="$(mktemp -d)"
    (
        cd "${REPO_ROOT}"
        "${REPO_ROOT}/${CONTROLLER_GEN}" object paths="./pkg/addons/${ADDON}/apis/..."
        "${REPO_ROOT}/${CONTROLLER_GEN}" crd paths="./pkg/addons/${ADDON}/apis/..." \
            output:crd:artifacts:config="${CRDS}"
    )
    # EndpointSlice is not exported: it stays a CRD, installed into the add-on's
    # own workspace.
    mkdir -p "${DIR}/assets/crds" "${DIR}/assets/kcp"
    mv "${CRDS}/${GROUP}_endpointslices.yaml" \
        "${DIR}/assets/crds/endpointslices.${GROUP}.yaml"
    # Templates are the infrastructure catalog: a kind of the add-on's own
    # workspace, which the export serves to bound workspaces from kcp's cache.
    # Its CRD is installed there, and its schema is what the export names.
    if [[ "${ADDON}" == "infrastructure" ]]; then
        cp "${CRDS}/infrastructure.railgrid.ai_templates.yaml" \
            "${DIR}/assets/crds/templates.infrastructure.railgrid.ai.yaml"
    fi
    # SharedSkills are the platform's skills, published the same way: a kind
    # of the ai add-on's own workspace, served to bound workspaces from kcp's
    # cache.
    if [[ "${ADDON}" == "ai" ]]; then
        cp "${CRDS}/ai.railgrid.ai_sharedskills.yaml" \
            "${DIR}/assets/crds/sharedskills.ai.railgrid.ai.yaml"
    fi
    if [[ "${ADDON}" == "agents" ]]; then
        APPS_CRDS="$(mktemp -d)"
        (
            cd "${REPO_ROOT}"
            "${REPO_ROOT}/${CONTROLLER_GEN}" object paths="./pkg/addons/apps/apis/..."
            "${REPO_ROOT}/${CONTROLLER_GEN}" crd paths="./pkg/addons/apps/apis/..." \
                output:crd:artifacts:config="${APPS_CRDS}"
        )
        for crd in "${APPS_CRDS}"/apps.ai.railgrid.ai_*.yaml; do
            plural="${crd##*/apps.ai.railgrid.ai_}"
            plural="${plural%.yaml}"
            if grep -qE "schema: v[0-9]+-[0-9a-f]+\.${plural//./\\.}\.apps\.ai\.railgrid\.ai$" "${DIR}/assets/kcp/apiexport.yaml"; then
                cp "${crd}" "${CRDS}/"
            fi
        done
        rm -rf "${APPS_CRDS}"
    fi
    (
        cd "${REPO_ROOT}"
        "${REPO_ROOT}/hack/apigen.sh" --input-dir "${CRDS}" --output-dir "${DIR}/assets/kcp"
    )
    rm -rf "${CRDS}"
    # apigen writes an APIExport per group. The add-on's own is
    # apiexport.yaml, hand-written because it also carries the permission
    # claims and the verbs; it takes only the schema names from here.
    rm -f "${DIR}/assets/kcp/apiexport-"*.yaml
    for schema in "${DIR}"/assets/kcp/apiresourceschema-*.yaml; do
        name="$(grep -m1 '^  name: v[0-9]' "${schema}" | awk '{print $2}')"
        suffix="${name#*.}"
        sed -i.bak -E "s/schema: v[0-9]+-[0-9a-f]+\.${suffix//./\\.}\$/schema: ${name}/" "${DIR}/assets/kcp/apiexport.yaml"
    done
    rm -f "${DIR}/assets/kcp/apiexport.yaml.bak"
done

# 7. The quickstart add-on, the one new add-ons start from. It is built on
#    pkg/addons/sdk/addon, which writes the schemas and the APIExport out of
#    the CRDs at init: the CRDs are all there is to generate.
echo "Generating the quickstart add-on API..."
(
    cd "${REPO_ROOT}"
    rm -rf pkg/addons/quickstart/crds
    "${REPO_ROOT}/${CONTROLLER_GEN}" object paths="./pkg/addons/quickstart/apis/..."
    "${REPO_ROOT}/${CONTROLLER_GEN}" crd paths="./pkg/addons/quickstart/apis/..." \
        output:crd:artifacts:config=pkg/addons/quickstart/crds
)

# 8. The quickstart add-on's flavours: with a database
#    (pkg/addons/quickstart-database) and with a backend, a controller and a
#    database (pkg/addons/quickstart-backend). Generated as step 7.
for FLAVOUR in quickstart-database quickstart-backend; do
    echo "Generating the ${FLAVOUR} add-on API..."
    (
        cd "${REPO_ROOT}"
        rm -rf "pkg/addons/${FLAVOUR}/crds"
        "${REPO_ROOT}/${CONTROLLER_GEN}" object paths="./pkg/addons/${FLAVOUR}/apis/..."
        "${REPO_ROOT}/${CONTROLLER_GEN}" crd paths="./pkg/addons/${FLAVOUR}/apis/..." \
            output:crd:artifacts:config="pkg/addons/${FLAVOUR}/crds"
    )
done

echo "Codegen complete."
