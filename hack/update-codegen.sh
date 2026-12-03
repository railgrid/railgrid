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

# Workspace is served only by the tenancy virtual workspace, which maps it
# onto the kcp Workspace underneath. It is never stored, so it must not become
# an APIResourceSchema in the export.
rm -f "${REPO_ROOT}/config/crds/tenants.railgrid.ai_workspaces.yaml"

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
        --plural-exceptions UserMembershipIndex:UserMembershipIndices
)

# 5. OpenAPI definitions for the kinds the tenancy virtual workspace serves.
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
        k8s.io/apimachinery/pkg/apis/meta/v1 \
        k8s.io/apimachinery/pkg/runtime \
        k8s.io/apimachinery/pkg/version
)

echo "Codegen complete."
