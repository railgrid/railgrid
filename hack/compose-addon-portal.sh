#!/usr/bin/env bash

# Copyright 2026 The Railgrid Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# compose-addon-portal.sh writes the pages (portal/) of one flavour of the
# add-on scaffold as a standalone Vite project:
#
#   hack/compose-addon-portal.sh <base|database|backend> <out-dir>
#
# The base flavour's pages are pkg/addons/quickstart/portal, whole. Another
# flavour's are its own pkg/addons/quickstart-<flavour>/portal/src (its
# kinds, its calls, its views) on the base's frame: the files below FRAME
# (the build, the custom element, the console's context, the layout styles),
# which every flavour shares and none copies. A flavour that ships a frame
# file of its own replaces the base's.
#
# Either way the console's source the pages import (@portal/...: all of
# portal/src/portalkit, and portal/src/addons and the files they import) is
# copied in at the same paths under src/: a project outside this repository
# has no console to import from.
#
# The export (hack/export-addon-scaffold.sh) writes a scaffold's portal/ with
# this, and the Makefile builds the flavours' pages in this repository with
# it, so what is built and tested here is what a scaffold ships. out-dir is
# replaced, except its node_modules and dist, so an install is reused.

set -o errexit
set -o nounset
set -o pipefail

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
BASE="${REPO_ROOT}/pkg/addons/quickstart/portal"
CONSOLE_SRC="${REPO_ROOT}/portal/src"
# The frame: what a flavour's pages take from the base's.
FRAME=(
    .gitignore env.d.ts package.json package-lock.json tsconfig.json vite.config.ts
    src/context.ts src/context.test.ts src/element.ts src/main.ts src/style.css
)

usage() {
    echo "usage: $0 <base|database|backend> <out-dir>" >&2
    exit 2
}
[[ $# -eq 2 ]] || usage
FLAVOUR="$1"
OUT="$2"
case "${FLAVOUR}" in
    base) SOURCE="" ;;
    database|backend) SOURCE="${REPO_ROOT}/pkg/addons/quickstart-${FLAVOUR}/portal" ;;
    *) usage ;;
esac

mkdir -p "${OUT}"
OUT=$(cd "${OUT}" && pwd)
find "${OUT}" -mindepth 1 -maxdepth 1 ! -name node_modules ! -name dist -exec rm -rf {} +

if [[ -z "${SOURCE}" ]]; then
    tar -C "${BASE}" --exclude='./node_modules' --exclude='./dist' -cf - . | tar -C "${OUT}" -xf -
else
    for file in "${FRAME[@]}"; do
        mkdir -p "$(dirname "${OUT}/${file}")"
        cp "${BASE}/${file}" "${OUT}/${file}"
    done
    # A flavour's own .gitignore is this repository's (its in-tree build):
    # the scaffold's is the frame's.
    tar -C "${SOURCE}" --exclude='./node_modules' --exclude='./dist' --exclude='./.gitignore' -cf - . | tar -C "${OUT}" -xf -
fi
mkdir -p "${OUT}/dist"
: >"${OUT}/dist/.gitkeep"

# The pages' imports of the console (@portal/<path> is portal/src/<path> in
# this repository), with all of portalkit and curated agentkit conversation
# primitives for add-ons wrapping agents: copied with every file they import,
# relatively, in turn. Package imports (vue, lucide-vue-next) are the pages'
# own dependencies.
seeds=()
while IFS= read -r file; do
    seeds+=("portalkit/${file#"${CONSOLE_SRC}/portalkit/"}")
done < <(find "${CONSOLE_SRC}/portalkit" -type f \( -name '*.ts' -o -name '*.vue' \) ! -name '*.test.*' | sort)
agentkit_seeds=(
    agentkit/agentClient.ts
    agentkit/markdown.ts
    agentkit/generativeUIHost.ts
    agentkit/styles.ts
    agentkit/ai.ts
    agentkit/activity.ts
    agentkit/conversation.ts
    agentkit/composer.ts
    agentkit/resourceCitations.ts
    agentkit/useResourceRouteCatalog.ts
    agentkit/AgentMarkdown.vue
    agentkit/AgentRequestCard.vue
    agentkit/AgentGenerativeUIView.vue
    agentkit/AgentPicker.vue
    agentkit/AgentSessionPicker.vue
    agentkit/AgentThread.vue
    agentkit/AgentThreadWorkspace.vue
    agentkit/AIConversationDeleteDialog.vue
    agentkit/AIConversationIdentity.vue
    agentkit/AIConversationRenameDialog.vue
    agentkit/AIMessage.vue
    agentkit/AIConversationTurn.vue
    agentkit/AIConversationLayout.vue
    agentkit/AIConversationHeader.vue
    agentkit/AIConversationRail.vue
    agentkit/AIConversationStatus.vue
    agentkit/AITranscript.vue
    agentkit/AITranscriptActivity.vue
    agentkit/AIActivityDisclosure.vue
    agentkit/AIActionRow.vue
    agentkit/AITurnProgress.vue
    agentkit/AIInterrupt.vue
    agentkit/AIResourceReferences.vue
    agentkit/AIComposer.vue
    agentkit/AIConversationComposer.vue
    agentkit/thread/index.ts
    agentkit/thread/useAgentThread.ts
    agentkit/thread/useWorkspaceAgents.ts
    agentkit/thread/activity.ts
)
seeds+=("${agentkit_seeds[@]}")
while IFS= read -r spec; do
    seeds+=("${spec}")
done < <(grep -rhoE "(from|import)[[:space:]]*\(?[[:space:]]*['\"]@portal/[^'\"?]+" "${OUT}/src" | sed -E "s/^.*@portal\///" | sort -u)
perl -e '
    use strict;
    use warnings;
    use File::Basename qw(dirname);
    use File::Path qw(make_path);
    use File::Copy qw(copy);
    my ($src, $dst, @queue) = @ARGV;
    my %seen;
    sub resolve {
        my ($rel) = @_;
        for my $candidate ($rel, "$rel.ts", "$rel.vue", "$rel/index.ts") {
            return $candidate if -f "$src/$candidate";
        }
        return undef;
    }
    while (@queue) {
        my $want = shift @queue;
        my $rel = resolve($want) or die "export: portal/src/$want is imported, and there is no such file\n";
        next if $seen{$rel}++;
        make_path(dirname("$dst/$rel"));
        copy("$src/$rel", "$dst/$rel") or die "export: copying portal/src/$rel: $!\n";
        open(my $fh, "<", "$src/$rel") or die "export: $rel: $!\n";
        my $text = do { local $/; <$fh> };
        close($fh);
        my $scan = $text;
        $scan =~ s{/\*.*?\*/}{}gs;
        $scan =~ s{(^|[;\s])//[^\n]*}{$1}gm;
        die "export: portal/src/$rel imports through an alias the copy cannot resolve\n" if $scan =~ /\bfrom\s+["\x27]@\//;
        while ($scan =~ /\b(?:from|import)\s*\(?\s*(?:\x27(\.{1,2}\/[^\x27?]+)(?:\?[^\x27]*)?\x27|"(\.{1,2}\/[^"?]+)(?:\?[^"]*)?")/g) {
            my $spec = defined($1) ? $1 : $2;
            my @parts;
            for my $segment (split m{/}, dirname($rel) . "/" . $spec) {
                next if $segment eq "." || $segment eq "";
                if ($segment eq "..") { pop @parts } else { push @parts, $segment }
            }
            push @queue, join("/", @parts);
        }
    }
' "${CONSOLE_SRC}" "${OUT}/src" "${seeds[@]}"
