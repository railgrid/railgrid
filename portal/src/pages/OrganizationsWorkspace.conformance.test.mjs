import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { runInNewContext } from 'node:vm'

const root = path.resolve(new URL('../../../', import.meta.url).pathname)
const portalSrc = path.join(root, 'portal', 'src')
const tenantSettingsPage = fs.readFileSync(path.join(portalSrc, 'pages/TenantSettingsPage.vue'), 'utf8')
const memberList = fs.readFileSync(path.join(portalSrc, 'components/MemberList.vue'), 'utf8')
const addMemberDialog = fs.readFileSync(path.join(portalSrc, 'components/AddMemberDialog.vue'), 'utf8')
const createServiceAccountDialog = fs.readFileSync(path.join(portalSrc, 'components/CreateServiceAccountDialog.vue'), 'utf8')
const organizationsPage = fs.readFileSync(path.join(portalSrc, 'pages/OrganizationsPage.vue'), 'utf8')
const organizationCreatePage = fs.readFileSync(path.join(portalSrc, 'pages/OrganizationCreatePage.vue'), 'utf8')
const accountMenu = fs.readFileSync(path.join(portalSrc, 'components/AccountAccessMenu.vue'), 'utf8')
const appLayout = fs.readFileSync(path.join(portalSrc, 'components/AppLayout.vue'), 'utf8')
const app = fs.readFileSync(path.join(portalSrc, 'App.vue'), 'utf8')
const tenant = fs.readFileSync(path.join(portalSrc, 'stores/tenant.ts'), 'utf8')
const router = fs.readFileSync(path.join(portalSrc, 'router/routes.ts'), 'utf8')
const switcher = fs.readFileSync(path.join(portalSrc, 'components/WorkspaceSwitcher.vue'), 'utf8')
const workspaceControlHeader = fs.readFileSync(path.join(portalSrc, 'components/WorkspaceControlHeader.vue'), 'utf8')
const popover = fs.readFileSync(path.join(portalSrc, 'composables/useAnchoredPopover.ts'), 'utf8')
const providerFrame = fs.readFileSync(path.join(portalSrc, 'pages/ProviderFrame.vue'), 'utf8')
const providersStore = fs.readFileSync(path.join(portalSrc, 'stores/providers.ts'), 'utf8')
const railgridUi = fs.readFileSync(path.join(root, 'provider-sdk/portalkit/railgrid-ui.css'), 'utf8')

function escapeRegExp(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

test('billing focus keeps navigation available unless the chooser can render', () => {
  const expression = tenantSettingsPage.match(/const billingPlanFocused = computed\(\(\) => ([\s\S]*?)\)\n/)[1]
  const context = {
    activeSection: { value: 'organizations' }, organizationPanel: { value: 'billing' },
    route: { query: { review: '1' } }, tenant: { orgUUID: 'org-a' },
    organizationSettingsOrg: { value: { uuid: 'org-a' } },
  }
  const focused = () => runInNewContext(expression, context)
  assert.equal(focused(), true)
  for (const org of [null, { uuid: 'org-b' }, { uuid: 'org-a', deletionRequestedAt: '2026-11-04' }]) {
    context.organizationSettingsOrg.value = org
    assert.equal(focused(), false)
  }
  context.organizationSettingsOrg.value = { uuid: 'org-a' }
  context.organizationPanel.value = 'general'
  assert.equal(focused(), false)
})

test('settings tabs preserve a Workspace-first scope hierarchy', () => {
  assert.match(tenantSettingsPage, /activeSection === 'workspaces' \? 'Workspace settings' : 'Organization settings'/)
  assert.match(tenantSettingsPage, /import Tabs from ['"]@\/portalkit\/Tabs\.vue['"]/)
  assert.match(tenantSettingsPage, /:tabs="visibleSettingsTabs"[\s\S]*:active="activeSection"[\s\S]*aria-label="Settings sections"/)
  const topLevelTabsStart = tenantSettingsPage.indexOf('const settingsTabs = [')
  const topLevelTabsEnd = tenantSettingsPage.indexOf('] as const', topLevelTabsStart)
  assert.ok(topLevelTabsStart >= 0 && topLevelTabsEnd > topLevelTabsStart)
  const topLevelTabs = tenantSettingsPage.slice(topLevelTabsStart, topLevelTabsEnd)
  assert.match(topLevelTabs, /id: 'organizations', label: 'Organization', icon: Building2/)
  assert.match(topLevelTabs, /id: 'workspaces', label: 'Workspace', icon: FolderTree/)
  assert.ok(topLevelTabs.indexOf("id: 'workspaces'") < topLevelTabs.indexOf("id: 'organizations'"))
  assert.doesNotMatch(topLevelTabs, /id: 'access'|id: 'service-accounts'/)
  assert.doesNotMatch(tenantSettingsPage, /workspaceSettingsTabs|workspaceSection/)
  assert.match(tenantSettingsPage, /const activeOrg = computed\(\(\) => tenant\.activeOrg\)/)
  assert.match(tenantSettingsPage, /if \(routePath\.value === '\/settings\/organizations'\) return 'organizations'/)
  assert.match(tenantSettingsPage, /router\.push\(scopePath\('\/settings\/organizations'\)\)/)
  assert.match(router, /path: ORGANIZATION_ROUTE \+ '\/settings\/organizations'/)
  assert.match(router, /name: 'settings-organizations'/)
  assert.match(tenantSettingsPage, /from: scopePath\(activeSection === 'organizations' \? '\/settings\/organizations' : '\/settings\/workspaces'\)/)
  assert.match(tenantSettingsPage, /const workspaces = computed<WorkspaceRow\[\]>\(\(\) =>/)
  assert.match(tenantSettingsPage, /workspace\.orgUUID === org/)
  assert.match(tenantSettingsPage, /await tenant\.fetchWorkspaces\(orgUUID, \{ selectDefault: false \}\)/)
  assert.match(tenantSettingsPage, /scopedOrgUUID\.value = null/)
  assert.match(tenantSettingsPage, /Choose an organization/)
  assert.doesNotMatch(tenantSettingsPage, /v-for="o in tenant\.orgs"/)
  assert.doesNotMatch(tenantSettingsPage, /New organization/)
})

test('organization settings are scoped to the selected org and gate governance writes', () => {
  assert.match(tenantSettingsPage, /const organizationSettingsOrg = computed\(\(\) =>/)
  assert.match(tenantSettingsPage, /managedOrgSnapshot\.value\?\.uuid === managedOrgTargetUUID\.value/)
  assert.match(tenantSettingsPage, /const organizationTargetUUID = computed\(\(\) => organizationSettingsOrg\.value\?\.uuid \?\? null\)/)
  assert.match(tenantSettingsPage, /<template v-else-if="activeSection === 'organizations'">/)

  const orgSectionStart = tenantSettingsPage.indexOf('<template v-else-if="activeSection === \'organizations\'">')
  const orgSectionEnd = tenantSettingsPage.indexOf('<!-- Issued-token modal.', orgSectionStart)
  assert.ok(orgSectionStart >= 0 && orgSectionEnd > orgSectionStart)
  const orgSection = tenantSettingsPage.slice(orgSectionStart, orgSectionEnd)
  assert.doesNotMatch(orgSection, /v-for="(?:o|org) in tenant\.orgs"/)
  assert.doesNotMatch(orgSection, /Create (?:a )?new organization|tenant\.createOrg/)
  assert.match(orgSection, /organizationSettingsOrg\.displayName/)
  assert.match(orgSection, /organizationSettingsOrg\.uuid/)
  assert.match(orgSection, /organizationSettingsOrg\.personal/)
  assert.match(tenantSettingsPage, /const canManageOrg = computed\(\(\) => organizationSettingsOrg\.value\?\.role === 'admin'\)/)
  assert.match(tenantSettingsPage, /const canEditOrg = computed\(\(\) => canManageOrg\.value && !organizationSettingsOrg\.value\?\.deletionRequestedAt\)/)
  assert.match(tenantSettingsPage, /const canManageOrgMembers = computed\(\(\) => canManageOrg\.value && !organizationSettingsOrg\.value\?\.deletionRequestedAt\)/)
  assert.match(tenantSettingsPage, /const canDeleteOrg = computed\(\(\) => canEditOrg\.value && !organizationSettingsOrg\.value\?\.personal\)/)
  assert.match(tenantSettingsPage, /startEditOrgName\(\): void[\s\S]*?if \(!org \|\| !canEditOrg\.value \|\| orgMemberBulkLocked\.value\) return/)
  assert.match(tenantSettingsPage, /saveOrgName\(\): Promise<void>[\s\S]*?if \(!target \|\| !canEditOrg\.value /)
  assert.match(tenantSettingsPage, /onAddOrgMember\(user: string[\s\S]*?if \(!target \|\| !canAddOrgMembers\.value \|\| orgMemberBulkLocked\.value \|\| orgBusy\.value\) return false/)
  assert.match(tenantSettingsPage, /onChangeOrgMemberRole\(user: string[\s\S]*?if \(!target \|\| !canManageOrgMembers\.value \|\| orgMemberBulkLocked\.value \|\| orgBusy\.value\) return/)
  assert.match(tenantSettingsPage, /onRemoveOrgMember\(user: string[\s\S]*?if \(!target \|\| !canManageOrgMembers\.value \|\| orgMemberBulkLocked\.value \|\| orgBusy\.value\) return/)
  assert.match(orgSection, /:readonly="!canManageOrgMembers"/)
  assert.match(orgSection, /v-if="canEditOrg"/)
  assert.match(orgSection, /v-if="canManageOrg"/)
})

test('organization switching sits beside the organization name, outside the page header', () => {
  const header = tenantSettingsPage.slice(tenantSettingsPage.indexOf('<header'), tenantSettingsPage.indexOf('</header>'))
  assert.doesNotMatch(header, /Switch organization|Switch or create organization/)
  const titleStart = tenantSettingsPage.indexOf('<h2 id="organization-settings-title"')
  const identityRow = tenantSettingsPage.slice(titleStart, tenantSettingsPage.indexOf('</div>', titleStart))
  assert.match(identityRow, /organizationSettingsOrg\.displayName/)
  assert.match(identityRow, /:to="\{ path: '\/organizations', query: \{ from: scopePath\('\/settings\/organizations'\) \} \}"/)
  assert.match(identityRow, /class="k-btn k-btn--ghost shrink-0"/)
  assert.match(identityRow, /Switch organization/)
  assert.doesNotMatch(tenantSettingsPage, /Switch or create organization|>\s*Change organization\s*</)
})

test('organization settings use the org MemberList contract and lifecycle actions', () => {
  const orgSectionStart = tenantSettingsPage.indexOf('<template v-else-if="activeSection === \'organizations\'">')
  const orgSectionEnd = tenantSettingsPage.indexOf('<!-- Issued-token modal.', orgSectionStart)
  const orgSection = tenantSettingsPage.slice(orgSectionStart, orgSectionEnd)
  assert.match(orgSection, /<MemberList/)
  assert.match(orgSection, /:members="orgMembers"/)
  assert.match(orgSection, /:loading="orgMembersLoading"/)
  assert.match(orgSection, /:loaded="orgMembersHasSnapshot"/)
  assert.match(orgSection, /:error="orgMembersError"/)
  assert.match(orgSection, /:stale="orgMembersHasSnapshot && !!orgMembersError"/)
  assert.match(orgSection, /:busy="orgMemberBusy"/)
  assert.match(orgSection, /:selectable="canManageOrgMembers"/)
  assert.match(orgSection, /v-model:selected-keys="selectedOrgMemberKeys"/)
  assert.match(orgSection, /:row-selectable="orgMemberRowSelectable"/)
  assert.match(orgSection, /:row-selection-disabled-reason="orgMemberRowSelectionDisabledReason"/)
  assert.match(orgSection, /:selection-label="orgMemberSelectionLabel"/)
  assert.match(orgSection, /:selection-disabled="orgMemberBulkBusy \|\| orgMemberSingleMutationBusy \|\| orgBusy/)
  assert.match(orgSection, /@change-role="onChangeOrgMemberRole"/)
  assert.match(orgSection, /@remove="onRemoveOrgMember"/)
  assert.match(orgSection, /onRemoveSelectedOrgMembers\(keys\)/)
  assert.match(tenantSettingsPage, /membership in every child workspace in this organization/)
  assert.match(orgSection, /Retry failed removals/)
  assert.match(orgSection, /@click="onRetryFailedOrgMemberRemovals"/)
  assert.match(orgSection, /incomplete/i)
  assert.match(orgSection, /scope-label="this organization"/)
  assert.match(tenantSettingsPage, /<AddMemberDialog\b[\s\S]*?:add="onAddOrgMember"/)
  assert.match(orgSection, /@change-role="onChangeOrgMemberRole"/)
  assert.match(orgSection, /@remove="onRemoveOrgMember"/)
  assert.match(tenantSettingsPage, /tenant\.listOrgMembers\(targetOrgUUID\)/)
  assert.match(tenantSettingsPage, /tenant\.addOrgMember\(target, user, role\)/)
  assert.match(tenantSettingsPage, /tenant\.patchOrgMemberRole\(target, user, role\)/)
  assert.match(tenantSettingsPage, /tenant\.removeOrgMember\(target, user, true\)/)
  assert.match(tenantSettingsPage, /mutate: \(context, item\) => tenant\.removeOrgMember\(context\.target, item\.user, true\)/)
  assert.match(tenantSettingsPage, /orgMemberBulkScopeGeneration\.value\+\+/)
  assert.match(tenantSettingsPage, /confirmDialog\(\{[\s\S]*Remove \$\{user\} from this organization/)
  assert.match(tenantSettingsPage, /message: 'They will lose organization-level access and membership in all child workspaces in this organization\.'/)
  assert.match(tenantSettingsPage, /tenant\.patchOrgDisplayName\(target, orgNameDraft\.value\.trim\(\)\)/)
  assert.match(tenantSettingsPage, /tenant\.deleteOrg\(target\)/)
  assert.match(tenantSettingsPage, /tenant\.undeleteOrg\(target\)/)
  assert.match(tenantSettingsPage, /toast\('ok', 'Organization deletion requested\. Restore it before the recovery window closes\.'/)
  assert.match(orgSection, /recovery window/)
  assert.match(orgSection, /Restore organization/)
})

test('organization deletion preserves a narrowly scoped recovery target and protects personal orgs', () => {
  assert.match(tenantSettingsPage, /const managedOrgSnapshot = ref</)
  assert.match(tenantSettingsPage, /const managedOrgTargetUUID = ref<string \| null>\(null\)/)
  assert.match(tenantSettingsPage, /const expectedOrgLifecycleRefresh = ref<string \| null>\(null\)/)
  assert.match(tenantSettingsPage, /managedOrgTargetUUID\.value = target/)
  assert.match(tenantSettingsPage, /managedOrgSnapshot\.value = \{[\s\S]*deletionRequestedAt: new Date\(\)\.toISOString\(\)/)
  assert.match(tenantSettingsPage, /expectedOrgLifecycleRefresh\.value = target/)
  assert.match(tenantSettingsPage, /watch\(\s*\[activeSection, \(\) => tenant\.orgUUID, \(\) => tenant\.workspaceMode\],/)
  assert.match(tenantSettingsPage, /\[section, orgUUID, workspaceMode\], \[previousSection, previousOrgUUID, previousWorkspaceMode\]\)/)
  assert.match(tenantSettingsPage, /orgMemberContextGeneration\+\+/)
  assert.match(tenantSettingsPage, /previousOrgUUID === expectedOrgLifecycleRefresh\.value[\s\S]*workspaceMode === 'workspace'/)
  assert.match(tenantSettingsPage, /previousOrgUUID === expectedOrgLifecycleRefresh\.value/)
  assert.match(tenantSettingsPage, /if \(!isExpectedDeleteRefresh\) \{[\s\S]*clearManagedOrgSnapshot\(\)/)
  assert.match(tenantSettingsPage, /if \(org\.personal\) \{[\s\S]*Personal organizations cannot be deleted\./)
  assert.match(tenantSettingsPage, /v-else-if="!organizationSettingsOrg\.deletionRequestedAt && organizationSettingsOrg\.personal"/)
  assert.doesNotMatch(tenantSettingsPage, /tenant\.selectOrg\(target\)|tenant\.selectOrganization\(target\)/)
})

test('workspace action columns remain headerless', () => {
  assert.match(tenantSettingsPage, /\{ key: 'actions', label: '', ariaLabel: 'Actions' \}/)
  assert.doesNotMatch(tenantSettingsPage, /\{ key: 'actions', label: 'Actions' \}/)
  assert.match(tenantSettingsPage, /const appAccessColumns = computed\(\(\) => \[[\s\S]*\{ key: 'actions', label: '', ariaLabel: 'Actions' \}/)
  assert.match(tenantSettingsPage, /const serviceAccountColumns = \[[\s\S]*\{ key: 'actions', label: '', ariaLabel: 'Actions' \}/)
})

test('account access keeps identity and organization rows compact', () => {
  const identityRow = accountMenu.indexOf('{{ email }}', accountMenu.indexOf('<Teleport'))
  const organizationRow = accountMenu.indexOf(':to="organizationDestination"')
  assert.ok(identityRow >= 0 && organizationRow > identityRow)
  const identityAndOrganizationRows = accountMenu.slice(identityRow, organizationRow)
  assert.doesNotMatch(identityAndOrganizationRows, /<span class="k-eyebrow">(?:Identity|Organization)<\/span>/)
  assert.doesNotMatch(identityAndOrganizationRows, /h-px bg-border-subtle/)
  assert.match(accountMenu, /const organizationDestination = computed\(\(\) => \(\{\s*path: '\/organizations',\s*query: \{ from: route\.fullPath \},\s*\}\)\)/)
  assert.match(memberList, /memberColumns[\s\S]*\{ key: 'actions', label: '', ariaLabel: 'Actions' \}/)
})

test('account popover actions leave focus on a connected control', () => {
  assert.match(accountMenu, /function closeMenu\(restoreFocus = false\)/)
  assert.match(accountMenu, /nextTick\(\(\) => triggerRef\.value\?\.focus\(\)\)/)

  const actionStart = accountMenu.indexOf('function emitAndClose')
  const actionEnd = accountMenu.indexOf('\n}\n\nfunction onRouteNavigation', actionStart)
  assert.ok(actionStart >= 0 && actionEnd > actionStart)
  assert.match(accountMenu.slice(actionStart, actionEnd), /emit\('cli'\)[\s\S]*closeMenu\(true\)/)

  const panel = accountMenu.slice(accountMenu.indexOf('<Teleport'))
  const navigationLinks = [...panel.matchAll(/<router-link\b[\s\S]*?<\/router-link>/g)]
  assert.ok(navigationLinks.length > 0)
  for (const [link] of navigationLinks) assert.match(link, /@click="closeMenu\(true\)"/)
  assert.match(panel, /query: \{ panel: 'billing' \}/)
})

test('settings use one top-level gap and one continuous Workspace detail page', () => {
  const tabsStart = tenantSettingsPage.indexOf('      <Tabs\n')
  const contentBoundary = tenantSettingsPage.indexOf("      <div :class=\"{ 'mt-4': !billingPlanFocused }\">", tabsStart)
  assert.ok(tabsStart >= 0 && contentBoundary > tabsStart)

  const tabsAndBoundary = tenantSettingsPage.slice(tabsStart, contentBoundary)
  assert.match(tabsAndBoundary, /@select="navigateSettings"\s*\/>\s*$/)

  const detailStart = tenantSettingsPage.indexOf('<!-- ========== Workspace detail ========== -->')
  const organizationStart = tenantSettingsPage.indexOf('<!-- Organization settings are scoped', detailStart)
  assert.ok(detailStart >= 0 && organizationStart > detailStart)
  const detail = tenantSettingsPage.slice(detailStart, organizationStart)
  const controlHeaderOffset = detail.indexOf('<WorkspaceControlHeader')
  const detailsOffset = detail.indexOf('<template #details>')
  const lifecycleOffset = detail.indexOf('<template v-if="canManageWs" #lifecycle>')
  const accessOffset = detail.indexOf('<!-- Access -->')
  const serviceAccountsOffset = detail.indexOf('<!-- Service accounts -->')
  assert.ok(controlHeaderOffset >= 0 && detailsOffset > controlHeaderOffset && lifecycleOffset > detailsOffset)
  assert.ok(accessOffset > lifecycleOffset && serviceAccountsOffset > accessOffset)
  const controlHeaderEnd = detail.indexOf('</WorkspaceControlHeader>', controlHeaderOffset)
  assert.ok(controlHeaderEnd > lifecycleOffset)
  const controlHeader = detail.slice(controlHeaderOffset, controlHeaderEnd)
  assert.match(controlHeader, /role="group" aria-label="Workspace details"/)
  assert.match(controlHeader, /aria-labelledby="workspace-danger-zone-title"/)
  assert.doesNotMatch(detail.slice(controlHeaderEnd), /Workspace details|workspace-danger-zone-title/)
  assert.doesNotMatch(detail, /:tabs="workspaceSettingsTabs"|aria-label="Workspace settings sections"/)
  assert.match(detail, /aria-labelledby="workspace-members-title"/)
  assert.match(detail, /aria-labelledby="workspace-app-access-title"/)
  assert.match(detail, /aria-labelledby="workspace-service-accounts-title"/)
  assert.doesNotMatch(detail, /workspaceSection/)
  assert.doesNotMatch(tenantSettingsPage, /<template v-else-if="activeSection === '(?:access|service-accounts)'">/)
})

test('active workspace settings retain lifecycle, access, and token controls without an inspector', () => {
  for (const pattern of [
    /tenant\.patchWorkspaceDisplayName/, /tenant\.downloadKubeconfig/,
    /tenant\.deleteWorkspace/, /tenant\.undeleteWorkspace/,
    /tenant\.listWorkspaceMembers/, /tenant\.listAppAccessGrants/, /tenant\.revokeAppAccessGrant/,
    /tenant\.listServiceAccounts/, /tenant\.issueSAToken/, /tenant\.revokeSATokens/,
    /role="dialog" aria-modal="true"/,
  ]) assert.match(tenantSettingsPage, pattern)
  assert.doesNotMatch(tenantSettingsPage, /newWorkspaceOpen|onCreateWorkspace|activateInspectedWorkspace|workspace-inspection-select/)
  assert.doesNotMatch(workspaceControlHeader, /Inspecting workspace|operating context|isActive|activate/)
  assert.match(workspaceControlHeader, /id="workspace-settings-title"/)
  assert.match(tenantSettingsPage, /scope-label="this workspace"[\s\S]*table-label="Workspace members"/)
  assert.match(tenantSettingsPage, /const canEditWs = computed\(\(\) => canManageWs\.value && !selWs\.value\?\.deletionRequestedAt\)/)
  assert.match(tenantSettingsPage, /:readonly="!canEditWs"/)
  assert.match(tenantSettingsPage, /v-if="selWs\.deletionRequestedAt"[\s\S]*management is unavailable while deletion is pending/)
  assert.match(tenantSettingsPage, /const requestRoute = route\.fullPath/)
  assert.match(tenantSettingsPage, /!isCurrentTarget\(target\) \|\| !canEditWs\.value \|\| route\.fullPath !== requestRoute/)
  assert.match(tenantSettingsPage, /await router\.push\(`\/\$\{target\.org\}\/settings\/organizations`\)/)
})

test('workspace settings share the canonical operating workspace route', () => {
  assert.match(router, /path: WORKSPACE_ROUTE \+ '\/settings\/workspaces'[\s\S]*name: 'settings-workspaces'/)
  assert.match(router, /path: WORKSPACE_ROUTE \+ '\/settings\/organizations'[\s\S]*name: 'settings-organizations'/)
  assert.match(router, /path: ORGANIZATION_ROUTE \+ '\/settings\/organizations'[\s\S]*name: 'settings-organization-overview'/)
  assert.doesNotMatch(tenantSettingsPage, /workspaceRouteUUID|normalizeWorkspaceSelection/)
  assert.match(tenantSettingsPage, /if \(tenant\.workspaceMode !== 'workspace' \|\| !tenant\.workspaceUUID\) return null/)
  assert.match(tenantSettingsPage, /workspace\.uuid === tenant\.workspaceUUID/)
  assert.match(tenantSettingsPage, /const selectedWorkspaceUUID = computed\(\(\) => selectedWorkspace\.value\?\.uuid \?\? null\)/)
  assert.match(tenantSettingsPage, /watch\(\s*selectedWorkspaceUUID,[\s\S]*Promise\.all\(\[reloadWsMembers\(\), reloadAppAccessGrants\(\), reloadSAs\(\)\]\)/)
  assert.doesNotMatch(tenantSettingsPage, /selectedWorkspaceUUID\.value =/)
})

test('service-account token responses are fenced before modal assignment', () => {
  const issueStart = tenantSettingsPage.indexOf('async function onIssueToken(uuid: string, name: string)')
  const issueEnd = tenantSettingsPage.indexOf('\n}\n\nasync function onRevokeTokens', issueStart)
  assert.ok(issueStart >= 0 && issueEnd > issueStart)
  const issue = tenantSettingsPage.slice(issueStart, issueEnd)
  assert.match(issue, /const tokenRequestRoute = route\.fullPath/)
  assert.match(issue, /const tokenRequestIsAdmin = canEditWs\.value/)
  assert.match(issue, /if \(!target \|\| !tokenRequestIsAdmin\) return/)
  assert.match(issue, /invalidateServiceAccountRequests\(\)[\s\S]*const tokenRequestGeneration = serviceAccountRequestGeneration/)
  assert.match(issue, /const tokenResponseIsCurrent =[\s\S]*tokenRequestGeneration === serviceAccountRequestGeneration[\s\S]*route\.fullPath === tokenRequestRoute[\s\S]*isCurrentTarget\(target\)[\s\S]*canEditWs\.value/)
  assert.doesNotMatch(issue, /workspaceSection|tokenRequestSection/)
  const responseFence = issue.indexOf('if (!tokenResponseIsCurrent) return')
  const modalAssignment = issue.indexOf('issuedToken.value = tok')
  assert.ok(responseFence >= 0 && modalAssignment > responseFence, 'stale token responses must be discarded before modal state assignment')
  assert.equal(issue.indexOf('await reloadSAs()', modalAssignment) > modalAssignment, true)
})

test('one-time token copy exposes manual recovery instead of swallowing failure', () => {
  const copyStart = tenantSettingsPage.indexOf('async function copyToken()')
  const copyEnd = tenantSettingsPage.indexOf('\n}\n\nfunction dismissToken', copyStart)
  assert.ok(copyStart >= 0 && copyEnd > copyStart)
  const copy = tenantSettingsPage.slice(copyStart, copyEnd)
  assert.match(copy, /tokenCopyError\.value = null/)
  assert.match(copy, /await navigator\.clipboard\.writeText/)
  assert.match(copy, /tokenCopyError\.value = 'The token could not be copied automatically\./)
  assert.doesNotMatch(copy, /\/\* ignore \*\//)
  assert.match(tenantSettingsPage, /id="issued-token-copy-error"/)
  assert.match(tenantSettingsPage, /role="alert"/)
  assert.match(tenantSettingsPage, /@focus="\(\$event\.target as HTMLTextAreaElement\)\.select\(\)"/)
  assert.match(tenantSettingsPage, /v-if="tokenVisible"[\s\S]*:value="issuedToken\.token"/)
  assert.match(tenantSettingsPage, /tokenVisible = !tokenVisible/)
  assert.match(tenantSettingsPage, /Show the token, then select it/)
  assert.match(tenantSettingsPage, /function dismissToken\(\)[\s\S]*tokenVisible\.value = false/)
  assert.match(tenantSettingsPage, /Close without copying/)
})

test('one-time token expiry is an explicit timestamp and invalid expiry is identified', () => {
  const start = tenantSettingsPage.indexOf('id="issued-token-description"')
  const end = tenantSettingsPage.indexOf('</p>', start)
  const description = tenantSettingsPage.slice(start, end)
  assert.match(description, /formatFullTimestamp\(issuedToken\.expiresAt\)/)
  assert.match(description, /<time :datetime="issuedToken\.expiresAt">/)
  assert.match(description, /Token expiry time unavailable/)
  assert.doesNotMatch(description, /<ResourceTimestamp/)
  assert.match(tenantSettingsPage, /Check the expiry when each token is issued/)
  assert.doesNotMatch(tenantSettingsPage, /Issued bearer tokens are short-lived/)
})

test('organization inventory uses the canonical queryable resource table', () => {
  const orgStart = tenantSettingsPage.indexOf('<template v-else-if="activeSection === \'organizations\'">')
  const inventoryStart = tenantSettingsPage.indexOf('id="organization-workspaces-title"')
  const inventoryEnd = tenantSettingsPage.indexOf('</ResourceTable>', inventoryStart) + '</ResourceTable>'.length
  assert.ok(inventoryStart > orgStart && inventoryEnd > inventoryStart)
  const inventory = tenantSettingsPage.slice(tenantSettingsPage.indexOf('<ResourceTable', inventoryStart), inventoryEnd)
  assert.match(inventory, /<ResourceTable/)
  assert.match(inventory, /:key="organizationSettingsOrg\.uuid"/)
  assert.match(inventory, /:columns="workspaceColumns"/)
  assert.match(inventory, /:rows="workspaceRows"/)
  assert.match(inventory, /aria-label="Organization workspaces"/)
  assert.match(inventory, /row-key="uuid"/)
  assert.match(inventory, /:interactive="false"/)
  assert.match(inventory, /searchable/)
  assert.match(inventory, /:search-keys="\['name', 'uuid'\]"/)
  assert.match(inventory, /:filters="workspaceFilters"/)
  assert.match(inventory, /paginated/)
  assert.match(inventory, /:loaded="workspaceListLoaded"/)
  assert.match(inventory, /:loading="workspaceListLoading"/)
  assert.match(inventory, /:error="workspaceListError"/)
  assert.match(inventory, /:stale="workspaceListLoaded && !!workspaceListError"/)
  assert.match(inventory, /retryable/)
  assert.match(inventory, /@retry="reloadScopedWorkspaces\(tenant\.orgUUID\)"/)
  assert.match(tenantSettingsPage.slice(inventoryStart, inventoryEnd), /All workspaces you can access in this organization, including those pending deletion/)
  assert.match(inventory, /Current workspace/)
  assert.doesNotMatch(inventory, /<ul|<li|<ResourceTableFilter|@row-click|Open workspace/)
  assert.doesNotMatch(tenantSettingsPage, /WORKSPACE_SEARCH_THRESHOLD|workspaceSearch|filteredWorkspaces|workspaceLifecycleFilter|workspaceFilterResultAnnouncement/)
})

test('organization inventory filters the complete set without changing context and keeps guarded restore', () => {
  assert.match(tenantSettingsPage, /const workspaceRows = computed\(\(\) => workspaces\.value\.map\(/)
  assert.match(tenantSettingsPage, /name: workspace\.displayName \|\| 'Untitled workspace'/)
  assert.match(tenantSettingsPage, /status: workspaceStatus\(workspace\)/)
  assert.match(tenantSettingsPage, /allLabel: 'All workspaces'/)
  for (const status of ['Ready', 'Provisioning', 'Deleting']) {
    assert.match(tenantSettingsPage, new RegExp(`value: '${status}', label: '${status}'`))
  }
  assert.match(tenantSettingsPage, /<ResourceTableActionButton\s+v-if="row\.deletionRequestedAt && !row\.deletionForced && row\.role === 'admin'"/)
  assert.match(tenantSettingsPage, /:label="`Restore workspace \$\{String\(row\.name\)\}`"/)
  assert.match(tenantSettingsPage, /:busy="restoringWorkspaceUUID === row\.uuid"/)
  assert.match(tenantSettingsPage, /:disabled="!workspaceInventoryVerified \|\| !!restoringWorkspaceUUID \|\| !!forceDeletingWorkspaceUUID \|\| workspaceDeleteBatchBusy"/)
  assert.match(tenantSettingsPage, /workspace\.role !== 'admin' \|\| !workspace\.deletionRequestedAt/)
  assert.match(tenantSettingsPage, /tenant\.undeleteWorkspace\(org, workspace\.uuid\)/)
})

test('settings adopts the winning workspace load after a concurrent startup request', () => {
  assert.match(tenantSettingsPage, /tenant\.workspaceLoadStateByOrg\[tenant\.orgUUID\] \?\? 'idle'/)
  assert.match(tenantSettingsPage, /loadState !== 'ready' && loadState !== 'error'/)
  assert.match(tenantSettingsPage, /scopedOrgUUID\.value = orgUUID/)
  assert.match(tenantSettingsPage, /workspaceListError\.value = loadState === 'error'/)
  assert.match(tenantSettingsPage, /if \(loadState === 'error'\) \{[\s\S]*workspaceListLoading\.value = false/)
  assert.match(tenantSettingsPage, /scopedOrgUUID\.value = orgUUID[\s\S]*workspaceListLoading\.value = false/)
})

test('workspace access and service-account data stay fenced to the current selection', () => {
  const membersStart = tenantSettingsPage.indexOf('async function reloadWsMembers()')
  const membersEnd = tenantSettingsPage.indexOf('\n}\n\nasync function onAddWsMember', membersStart)
  assert.ok(membersStart >= 0 && membersEnd > membersStart)
  const members = tenantSettingsPage.slice(membersStart, membersEnd)
  assert.match(members, /if \(!target \|\| selWs\.value\?\.deletionRequestedAt\)/)
  assert.match(members, /isCurrentTarget\(target\) && !selWs\.value\?\.deletionRequestedAt/)

  const appStart = tenantSettingsPage.indexOf('async function reloadAppAccessGrants()')
  const appEnd = tenantSettingsPage.indexOf('\n}\n\nasync function onRevokeAppAccess', appStart)
  assert.ok(appStart >= 0 && appEnd > appStart)
  const app = tenantSettingsPage.slice(appStart, appEnd)
  assert.match(app, /if \(!target \|\| selWs\.value\?\.deletionRequestedAt\)/)
  assert.match(app, /isCurrentTarget\(target\) && !selWs\.value\?\.deletionRequestedAt/)

  const serviceStart = tenantSettingsPage.indexOf('async function reloadSAs()')
  const serviceEnd = tenantSettingsPage.indexOf('\n}\n\nasync function onCreateSA', serviceStart)
  assert.ok(serviceStart >= 0 && serviceEnd > serviceStart)
  const service = tenantSettingsPage.slice(serviceStart, serviceEnd)
  assert.match(service, /const targetIsAdmin = canEditWs\.value/)
  assert.match(service, /if \(!target \|\| !targetIsAdmin\)/)
  assert.match(service, /isCurrentTarget\(target\) && canEditWs\.value/)
  assert.match(tenantSettingsPage, /clearWorkspaceAccessState\(\)[\s\S]*clearServiceAccountState\(\)[\s\S]*Promise\.all\(\[reloadWsMembers\(\), reloadAppAccessGrants\(\), reloadSAs\(\)\]\)/)
})

test('workspace access reload generations invalidate stale reads and let mutations win', () => {
  assert.match(tenantSettingsPage, /let wsMembersRequestGeneration = 0/)
  assert.match(tenantSettingsPage, /let appAccessRequestGeneration = 0/)
  assert.match(tenantSettingsPage, /let serviceAccountRequestGeneration = 0/)

  const membersStart = tenantSettingsPage.indexOf('async function reloadWsMembers()')
  const membersEnd = tenantSettingsPage.indexOf('\n}\n\nasync function onAddWsMember', membersStart)
  assert.ok(membersStart >= 0 && membersEnd > membersStart)
  const members = tenantSettingsPage.slice(membersStart, membersEnd)
  assert.match(members, /const requestGeneration = \+\+wsMembersRequestGeneration/)
  assert.match(members, /requestGeneration === wsMembersRequestGeneration && isCurrentTarget\(target\)/)
  assert.match(members, /finally \{[\s\S]*requestGeneration === wsMembersRequestGeneration && isCurrentTarget\(target\)/)
  const addMemberStart = tenantSettingsPage.indexOf('async function onAddWsMember')
  const addMemberEnd = tenantSettingsPage.indexOf('\n}\n\nasync function onChangeWsMemberRole', addMemberStart)
  assert.match(tenantSettingsPage.slice(addMemberStart, addMemberEnd), /invalidateWsMembersRequests\(\)[\s\S]*await tenant\.addWorkspaceMember/)

  const appStart = tenantSettingsPage.indexOf('async function reloadAppAccessGrants()')
  const appEnd = tenantSettingsPage.indexOf('\n}\n\nasync function onRevokeAppAccess', appStart)
  assert.ok(appStart >= 0 && appEnd > appStart)
  const app = tenantSettingsPage.slice(appStart, appEnd)
  assert.match(app, /const requestGeneration = \+\+appAccessRequestGeneration/)
  assert.match(app, /requestGeneration === appAccessRequestGeneration && isCurrentTarget\(target\)/)
  assert.match(app, /finally \{[\s\S]*requestGeneration === appAccessRequestGeneration && isCurrentTarget\(target\)/)
  const revokeAppStart = tenantSettingsPage.indexOf('async function onRevokeAppAccess')
  const revokeAppEnd = tenantSettingsPage.indexOf('\n}\n\n// ===== Workspace pane: service accounts', revokeAppStart)
  assert.match(tenantSettingsPage.slice(revokeAppStart, revokeAppEnd), /invalidateAppAccessRequests\(\)[\s\S]*await tenant\.revokeAppAccessGrant/)

  const serviceStart = tenantSettingsPage.indexOf('async function reloadSAs()')
  const serviceEnd = tenantSettingsPage.indexOf('\n}\n\nasync function onCreateSA', serviceStart)
  assert.ok(serviceStart >= 0 && serviceEnd > serviceStart)
  const service = tenantSettingsPage.slice(serviceStart, serviceEnd)
  assert.match(service, /const requestGeneration = \+\+serviceAccountRequestGeneration/)
  assert.match(service, /requestGeneration === serviceAccountRequestGeneration && isCurrentTarget\(target\)/)
  assert.match(service, /finally \{[\s\S]*requestGeneration === serviceAccountRequestGeneration && isCurrentTarget\(target\)/)
  const createSAStart = tenantSettingsPage.indexOf('async function onCreateSA')
  const createSAEnd = tenantSettingsPage.indexOf('\n}\n\nasync function onDeleteSA', createSAStart)
  assert.match(tenantSettingsPage.slice(createSAStart, createSAEnd), /invalidateServiceAccountRequests\(\)[\s\S]*await tenant\.createServiceAccount/)

  const clearAccessStart = tenantSettingsPage.indexOf('function clearWorkspaceAccessState(): void')
  const clearAccessEnd = tenantSettingsPage.indexOf('\n}\n\nfunction clearServiceAccountState', clearAccessStart)
  const clearAccess = tenantSettingsPage.slice(clearAccessStart, clearAccessEnd)
  assert.match(clearAccess, /invalidateWsMembersRequests\(\)/)
  assert.match(clearAccess, /invalidateAppAccessRequests\(\)/)
  const clearServiceStart = tenantSettingsPage.indexOf('function clearServiceAccountState(): void')
  const clearServiceEnd = tenantSettingsPage.indexOf('\n}\n\n// Access state is scoped', clearServiceStart)
  const clearService = tenantSettingsPage.slice(clearServiceStart, clearServiceEnd)
  assert.match(clearService, /invalidateServiceAccountRequests\(\)/)
  const scopeWatchStart = tenantSettingsPage.indexOf('watch(\n  [activeSection, () => tenant.orgUUID],')
  const scopeWatchEnd = tenantSettingsPage.indexOf('\n)\n\n// ===== Data loading per selected workspace', scopeWatchStart)
  assert.ok(scopeWatchStart >= 0 && scopeWatchEnd > scopeWatchStart)
  const scopeWatch = tenantSettingsPage.slice(scopeWatchStart, scopeWatchEnd)
  assert.match(scopeWatch, /clearWorkspaceAccessState\(\)/)
  assert.match(scopeWatch, /clearServiceAccountState\(\)/)
})

test('deleting workspace rows do not invent a recovery deadline', () => {
  assert.doesNotMatch(tenantSettingsPage, /WORKSPACE_GRACE_PERIOD_MS|30.day grace|30 days/)
  assert.match(tenantSettingsPage, /formatFullTimestamp\(workspace\.recoveryDeadline\)/)
  assert.match(tenantSettingsPage, /Recovery deadline: \$\{deadline\}/)
  assert.match(tenantSettingsPage, /Pending deletion\. Recovery deadline unavailable\./)

  assert.match(tenantSettingsPage, /deletion: workspaceDeletionCountdown\(workspace\)/)
  // A forced deletion has no countdown to show and no Restore to offer.
  assert.match(tenantSettingsPage, /if \(workspace\.deletionForced\) return 'Deleting now\. No recovery window\.'/)
  const inventoryStart = tenantSettingsPage.indexOf('id="organization-workspaces-title"')
  const inventoryEnd = tenantSettingsPage.indexOf('</ResourceTable>', inventoryStart) + '</ResourceTable>'.length
  const inventory = tenantSettingsPage.slice(tenantSettingsPage.indexOf('<ResourceTable', inventoryStart), inventoryEnd)
  assert.match(inventory, /<template #deletion="\{ row \}">/)
  assert.match(inventory, /\{\{ row\.deletion \}\}/)
  assert.match(inventory, /<StatusBadge :status="String\(row\.status\)"/)
  assert.match(inventory, /@click="restoreWorkspace\(row as unknown as WorkspaceRow, \$event\)"/)
  assert.match(inventory, /v-if="row\.deletionRequestedAt && !row\.deletionForced && row\.role === 'admin'"/)
  assert.match(inventory, /tone="danger"/)
  assert.match(inventory, /:disabled="!!workspaceForceDeleteDisabledReason\(row as unknown as WorkspaceRow\)"/)
  assert.match(inventory, /@click="forceDeleteWorkspace\(row as unknown as WorkspaceRow, \$event\)"/)


})

function assertQueryableResourceTable(source, { columns, rows, rowKey, loading, loaded, error, emptyText }) {
  assert.equal((source.match(/<ResourceTable\b/g) ?? []).length, 1)
  assert.match(source, new RegExp(`:columns="${columns}"`))
  assert.match(source, new RegExp(`:rows="${rows}"`))
  assert.doesNotMatch(source, /variant="simple"/)
  assert.match(source, /\bsearchable\b/)
  assert.match(source, /\bpaginated\b/)
  assert.match(source, /:search-keys=/)
  assert.match(source, /:interactive="false"/)
  assert.match(source, new RegExp(`row-key="${rowKey}"`))
  assert.match(source, new RegExp(`:loading="${loading}"`))
  assert.match(source, new RegExp(`:loaded="${loaded}"`))
  assert.match(source, new RegExp(`:error="${error}"`))
  assert.match(source, /:stale=/)
  assert.match(source, /\bretryable\b/)
  assert.match(source, /@retry=/)
  assert.match(source, emptyText)
  const bulkOutcomeDetails = source.replace(
    /<ul\b(?=[^>]*\baria-label="(?:Workspace member removal|App access revocation|Service account deletion) result details")[^>]*>[\s\S]*?<\/ul>/g,
    '',
  )
  assert.doesNotMatch(bulkOutcomeDetails, /<table\b|<ul\b|\bk-table\b/)
}

test('settings teardown retires requests and mutation contexts even when tenant IDs stay unchanged', () => {
  // Execute the actual teardown, invalidators, and context predicates. Only
  // their TypeScript signatures and Vue/browser dependencies are stubbed.
  function functionSource(name, parameters = '') {
    const start = tenantSettingsPage.indexOf(`function ${name}(`)
    const body = tenantSettingsPage.indexOf('{', start)
    const end = tenantSettingsPage.indexOf('\n}', body)
    assert.ok(start >= 0 && body > start && end > body, `missing ${name}`)
    return `function ${name}(${parameters}) ${tenantSettingsPage.slice(body, end + 2)}`
  }
  const cleanupStart = tenantSettingsPage.indexOf('onBeforeUnmount(() => {')
  const cleanupEnd = tenantSettingsPage.indexOf('\n})', cleanupStart)
  assert.ok(cleanupStart >= 0 && cleanupEnd > cleanupStart)
  const source = [
    ...['invalidateWsMembersRequests', 'invalidateAppAccessRequests', 'invalidateServiceAccountRequests'].map(name => functionSource(name)),
    ...['isCurrentWsMembersContext', 'isCurrentAppAccessContext', 'isCurrentServiceAccountContext', 'currentOrgMemberContext'].map(name => functionSource(name, 'context')),
    tenantSettingsPage.slice(cleanupStart, cleanupEnd + 3),
  ].join('\n')
  let teardown
  const generations = [
    'orgMembersRequest', 'orgMemberContextGeneration', 'workspaceListRequest',
    'wsMembersRequestGeneration', 'wsMembersContextGeneration',
    'appAccessRequestGeneration', 'appAccessContextGeneration',
    'serviceAccountRequestGeneration', 'serviceAccountContextGeneration',
  ]
  const state = {
    ...Object.fromEntries(generations.map(name => [name, 7])),
    creationFeedbackGeneration: 0, pageDisposed: false, workspaceDeleteScopeGeneration: 0,
    orgRenameGeneration: { value: 0 }, wsRenameGeneration: { value: 0 },
    settingsBulkScopeGeneration: { value: 0 },
    orgMemberBulkScopeGeneration: { value: 0 },
    saBulk: { resetSelection() {} },
    wsMemberBulk: { resetSelection() {} },
    orgMemberBulk: { resetSelection() {} },
    failedOrgMemberRemovals: { value: [] },
    appAccessBulk: { resetSelection() {} },
    selectedWorkspaceKeys: { value: [] },
    workspaceDeleteProgress: { value: null },
    workspaceDeleteSummary: { value: null },
    clearWorkspaceDeleteAnnouncement() {},
    workspaceDeleteBatchBusy: { value: false },
    activeSection: { value: 'workspaces' },
    selWs: { value: { uuid: 'workspace-a' } },
    canEditWs: { value: true },
    organizationTargetUUID: { value: 'org-a' },
    tenant: { orgUUID: 'org-a', clearError() {} },
    isCurrentTarget: target => target.org === 'org-a' && target.workspace === 'workspace-a',
    wsMembersLoading: { value: true },
    appAccessLoading: { value: true },
    sasLoading: { value: true },
    deletionCountdownTimer: null,
    onTokenDialogKeydown() {},
    tokenDismissed: false,
    dismissToken() { state.tokenDismissed = true },
    window: { removeEventListener() {}, clearInterval() {} },
    onBeforeUnmount(callback) { teardown = callback },
  }
  runInNewContext(source, state)
  const pendingWorkspaceMutation = { generation: 7, target: { org: 'org-a', workspace: 'workspace-a' } }
  const pendingOrgMutation = { generation: 7, target: 'org-a' }
  const workspacePredicates = ['isCurrentWsMembersContext', 'isCurrentAppAccessContext', 'isCurrentServiceAccountContext']
  for (const predicate of workspacePredicates) assert.equal(state[predicate](pendingWorkspaceMutation), true)
  state.activeSection.value = 'organizations'
  assert.equal(state.currentOrgMemberContext(pendingOrgMutation), true)

  teardown()

  assert.equal(state.tokenDismissed, true, 'teardown clears the one-time token')
  for (const generation of generations) assert.ok(state[generation] > 7, `${generation} must retire outstanding work`)
  assert.ok(state.settingsBulkScopeGeneration.value > 0, 'settings bulk operations are retired at teardown')
  assert.ok(state.orgMemberBulkScopeGeneration.value > 0, 'organization member bulk operations are retired at teardown')
  assert.equal(state.currentOrgMemberContext(pendingOrgMutation), false)
  state.activeSection.value = 'workspaces'
  for (const predicate of workspacePredicates) assert.equal(state[predicate](pendingWorkspaceMutation), false)
  for (const loading of ['wsMembersLoading', 'appAccessLoading', 'sasLoading']) assert.equal(state[loading].value, false)
})

test('settings access lists use the canonical queryable ResourceTable contract', () => {
  assert.match(memberList, /import ResourceTable from ['"]@\/portalkit\/ResourceTable\.vue['"]$/m)
  assert.match(memberList, /import ResourceTableDeleteButton from ['"]@\/portalkit\/ResourceTableDeleteButton\.vue['"]$/m)
  assertQueryableResourceTable(memberList, {
    columns: 'memberColumns',
    rows: 'memberRows',
    rowKey: 'user',
    loading: 'loading',
    loaded: 'loaded',
    error: 'error',
    emptyText: /:empty-text="memberEmptyText"/,
  })
  assert.match(memberList, /const memberRows = computed<Record<string, unknown>\[\]>\(\(\) =>\s*props\.members\.map\(/)
  assert.doesNotMatch(memberList, /v-if="loading"|v-else-if="members\.length/)
  assert.match(memberList, /:filters="memberFilters"/)
  assert.match(memberList, /const memberFilters[\s\S]*?key: 'role',[\s\S]*?label: 'Role'/)

  const appAccessStart = tenantSettingsPage.indexOf('<section v-if="showAppAccess && !selWs.deletionRequestedAt"')
  const appAccessEnd = tenantSettingsPage.indexOf('</section>', appAccessStart) + '</section>'.length
  assert.ok(appAccessStart >= 0 && appAccessEnd > appAccessStart)
  const appAccess = tenantSettingsPage.slice(appAccessStart, appAccessEnd)
  assertQueryableResourceTable(appAccess, {
    columns: 'appAccessColumns',
    rows: 'appAccessRows',
    rowKey: 'binding',
    loading: 'appAccessLoading',
    loaded: 'appAccessHasSnapshot',
    error: 'appAccessError',
    emptyText: /empty-text="No app access grants\./,
  })
  assert.match(tenantSettingsPage, /const appAccessRows = computed<Record<string, unknown>\[\]>\(\(\) =>\s*appAccessGrants\.value\.map\(/)
  assert.match(appAccess, /ResourceTableDeleteButton/)
  assert.doesNotMatch(appAccess, /v-if="appAccessLoading"|v-else-if="appAccessGrants\.length/)

  const serviceAccountsHeading = tenantSettingsPage.indexOf('<!-- Service accounts -->')
  const serviceAccountsStart = tenantSettingsPage.indexOf('<ResourceTable', serviceAccountsHeading)
  const serviceAccountsEnd = tenantSettingsPage.indexOf('</ResourceTable>', serviceAccountsStart) + '</ResourceTable>'.length
  assert.ok(serviceAccountsStart >= 0 && serviceAccountsEnd > serviceAccountsStart)
  const serviceAccounts = tenantSettingsPage.slice(serviceAccountsStart, serviceAccountsEnd)
  assertQueryableResourceTable(serviceAccounts, {
    columns: 'serviceAccountColumns',
    rows: 'serviceAccountRows',
    rowKey: 'uuid',
    loading: 'sasLoading',
    loaded: 'sasHasSnapshot',
    error: 'sasError',
    emptyText: /empty-text="No service accounts in this workspace\."/,
  })
  assert.match(tenantSettingsPage, /const serviceAccountRows = computed<Record<string, unknown>\[\]>\(\(\) =>\s*sas\.value\.map\(/)
  assert.match(serviceAccounts, /:filters="serviceAccountFilters"/)
  assert.match(tenantSettingsPage, /const serviceAccountFilters[\s\S]*?key: 'role',[\s\S]*?label: 'Role'/)
  assert.match(tenantSettingsPage, /import ActionMenu, \{ type ActionMenuItem \} from ['"]@\/portalkit\/ActionMenu\.vue['"]$/m)
  assert.equal((serviceAccounts.match(/<ActionMenu\b/g) ?? []).length, 1)
  assert.match(serviceAccounts, /:label="`Actions for \$\{String\(row\.displayName\)\}`"/)
  assert.match(serviceAccounts, /:items="serviceAccountActions\(String\(row\.uuid\)\)"/)
  assert.match(serviceAccounts, /:disabled="isSABusy\(String\(row\.uuid\)\) \|\| anySettingsAccessMutationBusy"/)
  assert.match(serviceAccounts, /<template #selection-actions=/)
  const serviceAccountRowActions = serviceAccounts.slice(serviceAccounts.indexOf('<template #actions="{ row }">'))
  assert.ok(serviceAccountRowActions.startsWith('<template #actions="{ row }">'))
  assert.match(serviceAccounts, /@select="onServiceAccountAction\(\$event, row\)"/)
  assert.doesNotMatch(serviceAccountRowActions, /<ResourceTableActionButton\b|<ResourceTableDeleteButton\b|<button\b/)
  assert.match(tenantSettingsPage, /type ServiceAccountOperation = 'issue' \| 'revoke' \| 'delete'/)
  assert.match(tenantSettingsPage, /const saBusy = ref<Record<string, ServiceAccountOperation>>\(\{\}\)/)
  assert.match(tenantSettingsPage, /function saOperation\(uuid: string\): ServiceAccountOperation \| undefined/)
  assert.match(tenantSettingsPage, /function beginSAOperation\(uuid: string, operation: ServiceAccountOperation\)/)
  assert.match(tenantSettingsPage, /beginSAOperation\(uuid, 'issue'\)/)
  assert.match(tenantSettingsPage, /beginSAOperation\(uuid, 'revoke'\)/)
  assert.match(tenantSettingsPage, /beginSAOperation\(uuid, 'delete'\)/)
  const menuActionsStart = tenantSettingsPage.indexOf('function serviceAccountActions(')
  const menuActionsEnd = tenantSettingsPage.indexOf('\nfunction beginSAOperation', menuActionsStart)
  assert.ok(menuActionsStart >= 0 && menuActionsEnd > menuActionsStart)
  const menuActions = tenantSettingsPage.slice(menuActionsStart, menuActionsEnd)
  assert.match(menuActions, /id: 'issue', label: 'Issue token', busy: saOperation\(uuid\) === 'issue'/)
  assert.match(menuActions, /id: 'revoke', label: 'Revoke tokens', tone: 'warning', busy: saOperation\(uuid\) === 'revoke'/)
  assert.match(menuActions, /id: 'delete', label: 'Delete service account', tone: 'danger', busy: saOperation\(uuid\) === 'delete'/)
  assert.match(menuActions, /await nextTick\(\)[\s\S]*if \(anySettingsAccessMutationBusy\.value \|\| !target \|\| !isCurrentTarget\(target\) \|\| activeSection\.value !== 'workspaces' \|\| isSABusy\(uuid\)\) return[\s\S]*action === 'issue'/)
  assert.match(menuActions, /action === 'issue'\) void onIssueToken\(uuid, name\)/)
  assert.match(menuActions, /action === 'revoke'\) void onRevokeTokens\(uuid, name\)/)
  assert.match(menuActions, /action === 'delete'\) void onDeleteSA\(uuid, name\)/)
  assert.doesNotMatch(serviceAccounts, /v-if="sasLoading"|v-else-if="sas\.length|<li\b/)
})

test('settings table reads delegate initial, stale, and retry states without duplicate banners', () => {
  // A denied read clears the snapshot before cached admin roles update.
  // Keep recovery visible without leaving the add/create form available.
  for (const [guard, permission, denied] of [
    ['canAddWsMembers', 'canEditWs', 'wsMembersReadDenied'],
    ['canAddOrgMembers', 'canManageOrgMembers', 'orgMembersReadDenied'],
    ['canCreateSA', 'canEditWs', 'sasReadDenied'],
  ]) {
    assert.ok(tenantSettingsPage.includes(`const ${guard} = computed(() => ${permission}.value && !${denied}.value)`))
    assert.ok(tenantSettingsPage.includes(`<button v-if="${guard}${guard === 'canCreateSA' ? ' && !showServiceAccountFirstRun' : ''}"`))
  }
  assert.match(tenantSettingsPage, /const showServiceAccountFirstRun = computed\(\(\) => canCreateSA\.value && sasHasSnapshot\.value && !sasLoading\.value && !sasError\.value && sas\.value\.length === 0 && !saTableQuery\.value\.trim\(\)\)/)
  assert.match(tenantSettingsPage, /<FirstRunGuide\s+v-if="showServiceAccountFirstRun"[\s\S]*?:steps="\[\]"[\s\S]*?@click="openServiceAccountDialog"/)
  for (const [rows, loading, loaded, error, key] of [
    ['wsMembers', 'wsMembersLoading', 'wsMembersHasSnapshot', 'wsMembersError', ':key="`${tenant.orgUUID}/${selectedWorkspaceUUID}`"'],
    ['orgMembers', 'orgMembersLoading', 'orgMembersHasSnapshot', 'orgMembersError', ':key="organizationTargetUUID ?? \'\'"'],
  ]) {
    const roster = [...tenantSettingsPage.matchAll(/<MemberList\b[\s\S]*?\/>/g)]
      .map(([source]) => source)
      .find(source => source.includes(`:members="${rows}"`))
    assert.ok(roster, `missing ${rows} roster`)
    assert.ok(roster.includes(key), `${rows} must reset controls when its authority changes`)
    assert.ok(roster.includes(`:loading="${loading}"`))
    assert.ok(roster.includes(`:loaded="${loaded}"`))
    assert.ok(roster.includes(`:error="${error}"`))
    assert.ok(roster.includes(`:stale="${loaded} && !!${error}"`))
    assert.match(roster, /\bretryable\b/)
    assert.match(roster, /@retry=/)
    assert.doesNotMatch(roster, /v-if=/)
  }
  const accessTables = [...tenantSettingsPage.matchAll(/<ResourceTable\b[\s\S]*?>/g)]
    .map(([source]) => source)
    .filter(source => /:rows="(?:appAccessRows|serviceAccountRows)"/.test(source))
  assert.equal(accessTables.length, 2)
  for (const table of accessTables) {
    assert.match(table, /:key="`\$\{tenant\.orgUUID\}\/\$\{selectedWorkspaceUUID\}(?:\/\$\{saTableRevision\})?`"/)
    assert.doesNotMatch(table, /v-if="(?:appAccess|sas)HasSnapshot/)
  }
  assert.doesNotMatch(tenantSettingsPage, /<div v-if="(?:orgMembers|wsMembers|appAccess|sas)(?:Error|Loading)/)
  assert.doesNotMatch(tenantSettingsPage, /Refreshing (?:organization members|workspace members|app access grants|service accounts)…/)
})

test('Workspace danger zone is recoverable, admin-only, and grouped in the Workspace card', () => {
  const headerStart = tenantSettingsPage.indexOf('<WorkspaceControlHeader')
  const headerEnd = tenantSettingsPage.indexOf('</WorkspaceControlHeader>', headerStart)
  const lifecycleStart = tenantSettingsPage.indexOf('<template v-if="canManageWs" #lifecycle>', headerStart)
  const lifecycleEnd = tenantSettingsPage.indexOf('</template>', lifecycleStart) + '</template>'.length
  assert.ok(lifecycleStart >= 0 && lifecycleEnd > lifecycleStart)
  assert.ok(headerStart >= 0 && lifecycleStart > headerStart && lifecycleEnd < headerEnd)
  const lifecycle = tenantSettingsPage.slice(lifecycleStart, lifecycleEnd)
  assert.match(lifecycle, /workspace-danger-zone-title[\s\S]*Danger zone/)
  assert.match(lifecycle, /Deleting starts a recovery window/)
  assert.match(lifecycle, /This workspace is pending deletion/)
  assert.match(lifecycle, /border border-danger\/20/)
  assert.match(lifecycle, /k-btn k-btn--danger[\s\S]*Delete workspace/)
  assert.match(lifecycle, /k-btn k-btn--ghost[\s\S]*Restore workspace/)
  assert.doesNotMatch(lifecycle, /irreversible/i)
  assert.match(lifecycle, /@click="onDeleteWorkspace"/)
  assert.match(lifecycle, /@click="onUndeleteWorkspace"/)
  assert.match(workspaceControlHeader, /\$slots\.lifecycle[\s\S]*slot name="lifecycle"/)
})

test('workspace creation retains explicit store selection control', () => {
  assert.doesNotMatch(tenantSettingsPage, /tenant\.createWorkspace|newWorkspaceOpen/)

  const storeStart = tenant.indexOf('async function createWorkspace(')
  const storeEnd = tenant.indexOf('\n\n  // bootstrap drives', storeStart)
  assert.ok(storeStart >= 0 && storeEnd > storeStart)
  const storeCreate = tenant.slice(storeStart, storeEnd)
  assert.match(storeCreate, /options: CreateWorkspaceOptions = \{\}/)
  assert.match(storeCreate, /const selectCreated = options\.selectCreated !== false/)
  assert.match(storeCreate, /fetchWorkspaces\(targetOrgUUID, \{ selectDefault: false \}\)/)
  assert.match(storeCreate, /isCurrentWorkspaceCreate\(targetOrgUUID, creationSequence, selectionRevisionAtStart\)[\s\S]*selectCreated/)

  const wizard = fs.readFileSync(path.join(portalSrc, 'components/FirstWorkspaceWizard.vue'), 'utf8')
  assert.match(wizard, /tenant\.createWorkspace\(tenant\.orgUUID, trimmed\.value\)/)
})

test('workspace creation and organization switching fence late responses', () => {
  const storeStart = tenant.indexOf('async function createWorkspace(')
  const storeEnd = tenant.indexOf('\n\n  // bootstrap drives', storeStart)
  assert.ok(storeStart >= 0 && storeEnd > storeStart)
  const storeCreate = tenant.slice(storeStart, storeEnd)
  assert.match(storeCreate, /const creationSequence = \+\+workspaceCreationSequence/)
  assert.match(storeCreate, /const selectionRevisionAtStart = selectionRevision/)
  assert.match(storeCreate, /const workspaceAtStart = workspaceUUID\.value/)
  assert.match(tenant, /function isCurrentWorkspaceCreate\(/)
  assert.match(storeCreate, /await hubMessage\(resp, 'Unable to create workspace'/)
  assert.match(storeCreate, /if \(isCurrentWorkspaceCreate\(targetOrgUUID, creationSequence, selectionRevisionAtStart\)\) \{\s*error.value = message/)
  assert.match(storeCreate, /if \(!isCurrentWorkspaceCreate\(targetOrgUUID, creationSequence, selectionRevisionAtStart\)\) return created/)
  assert.match(tenant, /creationSequence === workspaceCreationSequence/)
  assert.match(tenant, /selectionRevision === selectionRevisionAtStart/)
  assert.match(storeCreate, /workspaceUUID\.value === workspaceAtStart/)

  const fetchStart = tenant.indexOf('async function fetchWorkspaces(')
  const fetchEnd = tenant.indexOf('\n\n  function selectOrg', fetchStart)
  assert.ok(fetchStart >= 0 && fetchEnd > fetchStart)
  const fetchWorkspaces = tenant.slice(fetchStart, fetchEnd)
  assert.match(tenant, /const workspaceRequestEpochByOrg = new Map<string, number>\(\)/)
  assert.match(fetchWorkspaces, /const \{ epoch, selectionRevisionAtStart \} = beginWorkspaceRequest\(targetOrgUUID\)/)
  assert.match(fetchWorkspaces, /epoch !== workspaceRequestEpochByOrg\.get\(targetOrgUUID\)/)
  assert.match(fetchWorkspaces, /finishWorkspaceRequest\(targetOrgUUID\)/)
  assert.match(fetchWorkspaces, /if \(targetOrgUUID === orgUUID\.value\) \{\s*error\.value = `failed to list workspaces:/)
  assert.match(fetchWorkspaces, /catch \(e: unknown\)[\s\S]*if \(targetOrgUUID === orgUUID\.value\) error\.value = \(e as Error\)\.message/)

  const chooserStart = organizationsPage.indexOf('async function chooseOrganization(org: OrgRow,')
  const chooserEnd = organizationsPage.indexOf('\n}\n\nasync function retryFailedSwitch', chooserStart)
  assert.ok(chooserStart >= 0 && chooserEnd > chooserStart)
  const chooser = organizationsPage.slice(chooserStart, chooserEnd)
  assert.match(chooser, /if \(switchingOrg\.value\) return/)
  assert.match(chooser, /await router\.push\(`\/\$\{org\.uuid\}\/workspaces`\)/)
  assert.doesNotMatch(chooser, /tenant\.selectOrganization\(/)
  assert.match(chooser, /await router\.push\(`\/\$\{org\.uuid\}\/workspaces`\)/)
  assert.match(organizationsPage, /await tenant\.fetchWorkspaces\(orgUUID, \{ selectDefault: false \}\)/)
})

test('workspace list adoption follows the winning per-org load state', () => {
  const reloadStart = tenantSettingsPage.indexOf('async function reloadScopedWorkspaces(orgUUID: string | null)')
  const reloadEnd = tenantSettingsPage.indexOf('\n}\n\n// App bootstrap and the shell switcher', reloadStart)
  assert.ok(reloadStart >= 0 && reloadEnd > reloadStart)
  const reload = tenantSettingsPage.slice(reloadStart, reloadEnd)
  assert.match(reload, /const loadState = tenant\.workspaceLoadStateByOrg\[orgUUID\] \?\? 'idle'/)
  assert.match(reload, /if \(loadState === 'loading'\) return/)
  assert.match(reload, /if \(loadState === 'error'\) \{[\s\S]*workspaceListError\.value = tenant\.workspaceErrorByOrg\[orgUUID\] \?\? 'Failed to load workspaces\.'/)
  assert.match(reload, /if \(loadState !== 'ready'\) \{[\s\S]*workspaceListError\.value = 'Failed to load workspaces\.'/)
  assert.match(reload, /workspaceListError\.value = null/)
  assert.match(reload, /workspaceListLoading\.value = false/)
  assert.match(reload, /workspaceLoadStateByOrg\[orgUUID \?\? ''\] \?\? 'idle'\) !== 'loading'/)

  const adoptionStart = tenantSettingsPage.indexOf('// App bootstrap and the shell switcher')
  const adoptionEnd = tenantSettingsPage.indexOf('\n)\n\n// Organization switching happens', adoptionStart)
  assert.ok(adoptionStart >= 0 && adoptionEnd > adoptionStart)
  const adoption = tenantSettingsPage.slice(adoptionStart, adoptionEnd)
  assert.match(adoption, /workspaceLoadStateByOrg\[tenant\.orgUUID\]/)
  assert.match(adoption, /loadState === 'ready' && scopedOrgUUID\.value === orgUUID && !workspaceListError\.value/)
  assert.match(adoption, /if \(loadState === 'error'\) \{[\s\S]*workspaceListLoading\.value = false/)
  assert.match(adoption, /scopedOrgUUID\.value = orgUUID[\s\S]*workspaceListLoading\.value = false/)
  assert.match(tenantSettingsPage, /const workspaceListLoaded = computed\(\(\) => !!tenant\.orgUUID && scopedOrgUUID\.value === tenant\.orgUUID\)/)
  assert.match(tenantSettingsPage, /const workspaceListInitialLoading = computed\(\(\) => workspaceListLoading\.value && !workspaceListLoaded\.value\)/)
  assert.doesNotMatch(tenantSettingsPage, /scopedOrgUUID\.value !== org \|\| workspaceListLoading\.value/)
})

test('settings sections keep read failures local and expose independent retries', () => {
  for (const [state, loader, kind, retryLabel] of [
    ['orgMembersError', 'reloadOrgMembers', 'org-members', 'organization members'],
    ['wsMembersError', 'reloadWsMembers', 'workspace-members', 'workspace members'],
    ['appAccessError', 'reloadAppAccessGrants', 'app-access', 'app access grants'],
    ['sasError', 'reloadSAs', 'service-accounts', 'service accounts'],
  ]) {
    assert.match(tenantSettingsPage, new RegExp(`const ${state} = ref<string \\| null>`))
    const loaderStart = tenantSettingsPage.indexOf(`async function ${loader}`)
    assert.ok(loaderStart >= 0, `missing ${loader}`)
    const loaderEnd = tenantSettingsPage.indexOf('\n}\n\n', loaderStart)
    assert.ok(loaderEnd > loaderStart, `unterminated ${loader}`)
    const source = tenantSettingsPage.slice(loaderStart, loaderEnd)
    assert.match(source, new RegExp(`tenant\\.listReadError\\('${kind}'`))
    assert.match(source, /(?:request|requestGeneration) === .*Request/)
    assert.match(source, /finally \{[\s\S]*(?:request|requestGeneration) === .*Request/)
    assert.match(tenantSettingsPage, new RegExp(`@retry="${loader}(?:\\(\\))?"`))
    assert.match(tenantSettingsPage, new RegExp(`:error="${state}"`))
    assert.match(tenantSettingsPage, new RegExp(`Failed to load ${retryLabel.replace(/[.*+?^${}()|[\\]\\\\]/g, '\\\\$&')}`))
  }

  assert.match(tenant, /type ListReadKind = 'org-members' \| 'workspace-members' \| 'app-access' \| 'service-accounts'/)
  assert.match(tenant, /beginListRead\(kind: ListReadKind, targetOrgUUID: string/)
  assert.match(tenant, /interface ListReadStatus\s*\{[\s\S]*sequence: number[\s\S]*status: number \| null[\s\S]*denied: boolean/)
  assert.match(tenant, /finishListRead\(\s*read: \{ key: string; sequence: number \},\s*message: string \| null,\s*status: number \| null = null,\s*\)/)
  assert.match(tenant, /status === 401 \|\| status === 403/)
  assert.match(tenant, /function listReadDenied\([\s\S]*expectedSequence\?: number/)
  assert.match(tenant, /listReadStatus,\s*listReadDenied/)
  assert.match(tenant, /if \(listReadSequences\.get\(read\.key\) !== read\.sequence\) return/)
  assert.match(tenant, /context\.selectionRevisionAtStart !== selectionRevision/)

  for (const [loader, failurePrefix] of [
    ['listOrgMembers', 'failed to list org members'],
    ['listWorkspaceMembers', 'failed to list workspace members'],
    ['listAppAccessGrants', 'failed to list app access grants'],
    ['listServiceAccounts', 'failed to list service accounts'],
  ]) {
    const loaderStart = tenant.indexOf(`async function ${loader}`)
    const loaderEnd = tenant.indexOf('\n  async function ', loaderStart + 1)
    const source = tenant.slice(loaderStart, loaderEnd < 0 ? undefined : loaderEnd)
    assert.match(source, new RegExp(`publishListReadError\\(read, message, resp\\.status`), failurePrefix)
    assert.match(source, /finishListRead\(read, null, resp\.status\)/)
    assert.match(source, new RegExp(`readException\\('${failurePrefix}'`))
  }

  for (const [loader, kind] of [
    ['reloadOrgMembers', 'org-members'],
    ['reloadWsMembers', 'workspace-members'],
    ['reloadAppAccessGrants', 'app-access'],
    ['reloadSAs', 'service-accounts'],
  ]) {
    const loaderStart = tenantSettingsPage.indexOf(`async function ${loader}`)
    const loaderEnd = tenantSettingsPage.indexOf('\n}\n\n', loaderStart)
    const source = tenantSettingsPage.slice(loaderStart, loaderEnd)
    assert.match(source, new RegExp(`tenant\\.listReadDenied\\('${kind}'`))
    assert.match(source, /if \(readDenied\) \{[\s\S]*HasSnapshot\.value = false/)
    assert.match(source, /else if \(readError\) \{[\s\S]*(?:last[\s\S]*successful|prior rows|sentinel)/)
  }
})

test('app access is always scoped to the inspected workspace', () => {
  assert.match(tenantSettingsPage, /const showAppAccess = computed\(\(\) => !!selWs\.value\)/)
  assert.match(tenantSettingsPage, /tenant\.listAppAccessGrants\(target\.org, target\.ws\)/)
  assert.match(tenantSettingsPage, /tenant\.revokeAppAccessGrant\(target\.org, target\.ws, grant\.binding\)/)
  assert.doesNotMatch(tenantSettingsPage, /useProvidersStore|providers\.|providerBindings|activeWorkspaceBindings/)

  const appAccessStart = tenantSettingsPage.indexOf('<section v-if="showAppAccess && !selWs.deletionRequestedAt"')
  const appAccessEnd = tenantSettingsPage.indexOf('</section>', appAccessStart) + '</section>'.length
  assert.ok(appAccessStart >= 0 && appAccessEnd > appAccessStart)
  const appAccess = tenantSettingsPage.slice(appAccessStart, appAccessEnd)
  assert.match(appAccess, /App access/)
  assert.match(appAccess, /:rows="appAccessRows"/)
  assert.match(appAccess, /@retry="reloadAppAccessGrants"/)
})

test('settings route names preserve the organizations section with trailing slashes', () => {
  const activeStart = tenantSettingsPage.indexOf('const activeSection = computed<SettingsSection>(() => {')
  const activeEnd = tenantSettingsPage.indexOf('\n})\n\nfunction navigateSettings', activeStart)
  assert.ok(activeStart >= 0 && activeEnd > activeStart)
  const activeSection = tenantSettingsPage.slice(activeStart, activeEnd)
  const routeNameOffset = activeSection.indexOf("route.name === 'settings-organizations'")
  const normalizedPathOffset = activeSection.indexOf("routePath.value.replace(/\\/+$/, '')")
  assert.ok(routeNameOffset >= 0 && normalizedPathOffset > routeNameOffset)
  assert.match(activeSection, /if \(route\.name === 'settings-organizations'\) return 'organizations'/)
  assert.ok(activeSection.includes("routePath.value.replace(/\\/+$/, '') === '/settings/organizations'"))
  assert.match(router, /path: ORGANIZATION_ROUTE \+ '\/settings\/organizations'[\s\S]*name: 'settings-organization-overview'/)
})

test('choosing the current organization continues to the requested destination', () => {
  const chooserStart = organizationsPage.indexOf('async function chooseOrganization(org: OrgRow,')
  const chooserEnd = organizationsPage.indexOf('\n}\n\nasync function retryFailedSwitch', chooserStart)
  assert.ok(chooserStart >= 0 && chooserEnd > chooserStart)
  const chooser = organizationsPage.slice(chooserStart, chooserEnd)
  const currentOrgStart = chooser.indexOf('if (org.uuid === tenant.orgUUID)')
  const currentOrgEnd = chooser.indexOf('\n    return\n  }', currentOrgStart)
  assert.ok(currentOrgStart >= 0 && currentOrgEnd > currentOrgStart)
  const currentOrg = chooser.slice(currentOrgStart, currentOrgEnd)
  assert.match(currentOrg, /const target = destination \?\? \(backPath\.value === '\/' \? `\/\$\{org\.uuid\}\/workspaces` : backPath\.value\)/)
  assert.match(currentOrg, /await router\.replace\(target\)/)
  assert.match(currentOrg, /failedContinue\.value = \{ org, destination: target \}/)
  assert.match(currentOrg, /localError\.value = null/)
  assert.doesNotMatch(currentOrg, /selectOrganization|fetchWorkspaces/)
  assert.match(organizationsPage, /const backPath = computed\(\(\) => validatedInternalPath\(route\.query\.from\)\)/)
})

function extractValidatedInternalPath() {
  const start = organizationsPage.indexOf('function validatedInternalPath(')
  const end = organizationsPage.indexOf('\n}\n\nconst backPath', start)
  assert.ok(start >= 0 && end > start)
  const signature = organizationsPage.slice(start, organizationsPage.indexOf('{', start))
    .trim()
    .replace(/: unknown\)\s*:\s*string$/, ')')
  const body = organizationsPage.slice(organizationsPage.indexOf('{', start), end + 2)
  return new Function(`return ${signature}${body}`)()
}

test('Account & Access opens the chooser regardless of organization count', () => {
  const match = accountMenu.match(/const organizationDestination = computed\(\(\) => (\([\s\S]*?\))\)/)
  assert.ok(match)
  for (const count of [0, 1, 2]) {
    const destination = new Function('tenant', 'route', `return ${match[1]}`)(
      { orgs: Array(count).fill({}) }, { fullPath: '/settings/organizations' },
    )
    assert.deepEqual(destination, { path: '/organizations', query: { from: '/settings/organizations' } })
  }
  assert.match(router, /path: '\/organizations'/)
})

test('organization chooser is a standalone full-viewport surface without app chrome', () => {
  assert.doesNotMatch(organizationsPage, /\bAppLayout\b/)
  assert.doesNotMatch(organizationsPage, /TerminalDock|AccountAccessMenu|WorkspaceSwitcher/)
  assert.match(organizationsPage, /<div class="relative flex min-h-screen[^>]*bg-surface">/)
  assert.match(organizationsPage, /<div class="contour-grid contour-grid-fade pointer-events-none/)
  assert.doesNotMatch(organizationsPage, /<div class="contour-grid relative flex min-h-screen/)
  assert.match(organizationsPage, /<header[^>]*max-w-4xl/)
  assert.match(organizationsPage, /<span[^>]*>RAILGRID<\/span>/)
  assert.match(organizationsPage, /<main[^>]*items-start[^>]*justify-center/)
  assert.doesNotMatch(organizationsPage, /<main[^>]*lg:items-center|<main[^>]*items-center/)
  assert.match(organizationsPage, /<section class="w-full max-w-2xl"[^>]*aria-labelledby=/)
  assert.match(organizationsPage, /Choose an organization to continue/)
  assert.doesNotMatch(organizationsPage, /Manage organizations/)
  assert.doesNotMatch(organizationsPage, /authority context/i)
  assert.doesNotMatch(organizationsPage, /workspaceState(?:Class)?|Ready workspace available|Workspace provisioning|Workspace deletion in progress/)
  assert.doesNotMatch(organizationsPage, /Workspace is selected after switching|Organization is the authority boundary/)
  assert.doesNotMatch(organizationsPage, /k-badge|\bCurrent\b/)
  assert.doesNotMatch(organizationsPage, /Search|filteredOrgs|const search|v-model="search"/)
})

test('standalone chooser hides the persistent terminal dock without unmounting it', () => {
  assert.match(app, /import \{ useRoute, useRouter \} from 'vue-router'/)
  assert.match(app, /const hideTerminalDock = computed\(\s*\(\) => route\.name === 'workspace-chooser' \|\| route\.name === 'onboarding' \|\| route\.path === '\/organizations' \|\| route\.path\.startsWith\('\/organizations\/'\),\s*\)/s)
  assert.match(app, /<TerminalDock[^>]*v-show="!gettingStartedFocused && !hideTerminalDock && !scopeBlocked" \/>/)
  assert.doesNotMatch(app, /<TerminalDock v-if=/)
})

test('standalone chooser keeps back, create, and recovery actions visible', () => {
  assert.match(organizationsPage, /<router-link :to="backPath"[^>]*k-back-action/)
  assert.match(organizationsPage, /path: '\/organizations\/new', query: \{ from: backPath \}/)
  assert.match(organizationsPage, /Create organization/)
  assert.match(organizationsPage, /path: '\/organizations\/new', query: \{ from: backPath \}[^>]*class="k-btn k-btn--primary/)
  assert.doesNotMatch(organizationsPage, /path: '\/organizations\/new', query: \{ from: backPath \}[^>]*class="k-btn k-btn--ghost/)
  assert.doesNotMatch(organizationsPage, /Manage organizations/)
  assert.match(organizationsPage, /Loading organizations/)
  assert.match(organizationsPage, /No organizations yet/)
  assert.match(organizationsPage, /Retry/)
})

test('organization creation is a shell-free one-field flow with recoverable errors', () => {
  assert.match(router, /path: '\/organizations\/new'/)
  assert.match(router, /OrganizationCreatePage\.vue/)
  assert.doesNotMatch(organizationCreatePage, /AppLayout|TerminalDock|AccountAccessMenu|WorkspaceSwitcher/)
  assert.match(organizationCreatePage, /<div class="relative flex min-h-screen[^>]*bg-surface">/)
  assert.match(organizationCreatePage, /<div class="contour-grid contour-grid-fade pointer-events-none/)
  assert.match(organizationCreatePage, /<main[^>]*items-start[^>]*justify-center/)
  assert.doesNotMatch(organizationCreatePage, /<main[^>]*lg:items-center|<main[^>]*items-center/)
  assert.equal((organizationCreatePage.match(/<input\b/g) ?? []).length, 1)
  assert.match(organizationCreatePage, /@submit\.prevent="createOrganization"/)
  assert.match(organizationCreatePage, /tenant\.createOrg\(displayName\)/)
  assert.match(organizationCreatePage, /:disabled="creating \|\| !organizationName\.trim\(\)"/)
  assert.match(organizationCreatePage, /v-if="localError"/)
  assert.match(organizationCreatePage, /const chooserPath = computed\(\(\) => \(\{\s*path: '\/organizations',\s*query: \{ from: backPath\.value \},\s*\}\)\)/s)
  assert.equal((organizationCreatePage.match(/<router-link v-if="!creating" :to="chooserPath"/g) ?? []).length, 2)
  assert.equal((organizationCreatePage.match(/<button v-else[\s\S]*?disabled[\s\S]*?aria-disabled="true"[\s\S]*?<\/button>/g) ?? []).length, 2)
  assert.match(organizationCreatePage, /const submittingRoute = \{\s*name: route\.name,\s*fullPath: route\.fullPath,\s*\}/s)
  assert.match(organizationCreatePage, /if \(\s*route\.name === submittingRoute\.name &&\s*route\.fullPath === submittingRoute\.fullPath[\s\S]*?await router\.replace\(`\/\$\{created\.uuid\}\/workspaces\?preparing=1`\)/s)
  assert.doesNotMatch(organizationCreatePage, /router-link :to="backPath"/)
  assert.match(organizationCreatePage, />Cancel<\/router-link>/)
  assert.match(organizationCreatePage, /<h1[^>]*class="k-create-title"/)
  assert.match(organizationCreatePage, /<form class="k-create-surface"/)
  assert.match(organizationCreatePage, /class="k-create-actions"/)
  assert.match(organizationCreatePage, /<InlineNotification v-if="localError" id="organization-name-error"/)
  assert.match(organizationCreatePage, /await router\.replace\(`\/\$\{created\.uuid\}\/workspaces\?preparing=1`\)/)
})

test('organization Back validation stays same-origin and cannot loop into the chooser', () => {
  const validate = extractValidatedInternalPath()
  assert.equal(validate('/dashboard'), '/dashboard')
  assert.equal(validate('/dashboard?tab=one#top'), '/dashboard?tab=one#top')
  assert.equal(validate('//evil.example/path'), '/')
  assert.equal(validate('https://evil.example/path'), '/')
  assert.equal(validate('/organizations?from=/dashboard'), '/')
  assert.equal(validate('/login'), '/')
  assert.equal(validate('/auth/callback'), '/')
  assert.equal(validate(['/settings/workspaces', '/dashboard']), '/settings/workspaces')
})

test('account popover uses a dialog with ordinary Tab order', () => {
  assert.match(accountMenu, /role="dialog"[\s\S]*aria-label="Account and access"[\s\S]*tabindex="-1"/)
  assert.match(accountMenu, /panelRef\.value\?\.focus\(\)/)
  assert.doesNotMatch(accountMenu, /function onTriggerKeydown\(event: KeyboardEvent\)/)
  assert.doesNotMatch(accountMenu, /function focusMenuItem\(index: number\)/)
  assert.doesNotMatch(accountMenu, /@keydown="onTriggerKeydown"/)
  assert.match(accountMenu, /@keydown="onPanelKeydown"/)

  const keydownStart = accountMenu.indexOf('function onPanelKeydown(event: KeyboardEvent)')
  const keydownEnd = accountMenu.indexOf('\n}\n\nfunction onDocumentKeydown', keydownStart)
  assert.ok(keydownStart >= 0 && keydownEnd > keydownStart)
  const keydown = accountMenu.slice(keydownStart, keydownEnd)
  assert.match(keydown, /event\.key !== 'Escape'/)
  assert.match(keydown, /event\.preventDefault\(\)/)
  assert.match(keydown, /closeMenu\(true\)/)
  assert.doesNotMatch(keydown, /ArrowDown|ArrowUp|Home|End/)
  assert.match(accountMenu, /event\.key !== 'Tab' \|\| deferredTabClose !== undefined/)
})

test('account developer access gates unverified Workspace context without another visible status row', () => {
  assert.match(accountMenu, /type DeveloperWorkspaceState = 'loading' \| 'error' \| 'organization' \| 'pending' \| 'ready'/)
  assert.match(accountMenu, /tenant\.orgLoadState === 'error' \|\| tenant\.orgError \|\| tenant\.workspaceLoadState === 'error' \|\| workspaceReadError\.value/)
  assert.match(accountMenu, /tenant\.orgLoadState !== 'ready'[\s\S]*!tenant\.workspaceSelectionHydrated[\s\S]*tenant\.workspaceLoadState !== 'ready'[\s\S]*tenant\.workspaceTransitioning/)
  assert.match(accountMenu, /if \(!tenant\.activeOrg\) return 'error'/)
  assert.match(accountMenu, /if \(tenant\.workspaceMode === 'organization' \|\| !tenant\.workspaceUUID\) return 'organization'/)
  assert.match(accountMenu, /if \(!tenant\.activeWorkspace\) return 'error'/)
  assert.match(accountMenu, /if \(!tenant\.activeWorkspaceUsable\) return 'pending'/)
  assert.match(accountMenu, /:disabled="!developerAccessReady"/)
  assert.match(accountMenu, /v-if="developerAccessReady"[\s\S]*:to="scopePath\('\/mcp'\)"/)
  assert.match(accountMenu, /:title="developerAccessDisabledReason"/)
  assert.doesNotMatch(accountMenu, /Using Workspace|developerScopeId|retryWorkspaceContext/)
  // Static-token users have no email; the menu must still show the member
  // ID others add them with, and let them copy it.
  assert.match(accountMenu, /if \(auth\.memberId\) return 'Signed in with a token'/)
  assert.match(accountMenu, /v-if="auth\.memberId"[\s\S]*@click="copyMemberId"/)
  assert.match(accountMenu, /void auth\.fetchSelf\(\)/)
  assert.match(railgridUi, /\.k-menu-item:focus-visible\s*\{[^}]*outline: 2px solid var\(--color-accent/s)
  assert.match(railgridUi, /\.k-menu-item:disabled,[\s\S]*\.k-menu-item\[aria-disabled="true"\][\s\S]*opacity: 0\.45/)
})

test('member role controls have resource-specific names and use muted badges', () => {
  // Typing an email suggests matching people from the rate-limited search,
  // as an accessible combobox; existing members are not suggested again.
  assert.match(addMemberDialog, /useUserSuggestions\(newUser\)/)
  assert.match(addMemberDialog, /role="combobox"[\s\S]*:aria-expanded="showSuggestions"[\s\S]*:aria-controls="listboxId"/)
  assert.match(addMemberDialog, /role="listbox"[\s\S]*role="option"[\s\S]*:aria-selected="index === activeSuggestion"/)
  assert.match(addMemberDialog, /!existing\.has\(person\.user\)/)

  const roleStart = memberList.indexOf('<template #role="{ row }">')
  const roleEnd = memberList.indexOf('</template>', roleStart)
  assert.ok(roleStart >= 0 && roleEnd > roleStart)
  const role = memberList.slice(roleStart, roleEnd)
  assert.match(role, /class="k-badge k-badge--muted/)
  assert.doesNotMatch(role, /rounded-sm|border-border-default|k-badge__dot/)

  const roleSelectStart = role.indexOf('<select')
  assert.ok(roleSelectStart >= 0)
  const roleSelect = role.slice(roleSelectStart)
  assert.match(roleSelect, /:aria-label="`Role for \$\{memberUser\(row\)\} in \$\{scopeLabel\}`"/)
})

test('compact settings creation is separated from collection search and token issuance', () => {
  assert.doesNotMatch(memberList, /<form\b|newUser|newRole|useUserSuggestions/)
  assert.doesNotMatch(tenantSettingsPage, /newSAName|newSARole/)
  assert.match(tenantSettingsPage, /<CreateServiceAccountDialog\b[\s\S]*?:create="onCreateSA"/)

  for (const dialog of [addMemberDialog, createServiceAccountDialog]) {
    assert.match(dialog, /<dialog\b[\s\S]*:aria-labelledby=[\s\S]*@cancel\.prevent="close"/)
    assert.match(dialog, /\.showModal\(\)/)
    assert.match(dialog, /<form @submit\.prevent="submit">/)
    assert.match(dialog, /<label\b/)
    assert.match(dialog, /ref<'admin' \| 'member'>\('member'\)/)
    assert.match(dialog, /v-if="error"[\s\S]*role="alert"/)
    assert.doesNotMatch(dialog, /tenant\.issueSAToken|newUser\.value = ''|name\.value = ''/)
  }
  assert.match(addMemberDialog, /Adding someone here grants access to this workspace only/)
  assert.match(addMemberDialog, /Organization settings/)
  assert.match(createServiceAccountDialog, /Issue token/)
})

test('organization selection clears workspace and fences workspace-scoped pages', () => {
  assert.match(organizationsPage, /await router\.push\(`\/\$\{org\.uuid\}\/workspaces`\)/)
  assert.match(organizationsPage, /await router\.push\(`\/\$\{org\.uuid\}\/workspaces`\)/)
  const selectionStart = tenant.indexOf('async function selectOrganization(')
  const selectionEnd = tenant.indexOf('\n  function selectWorkspace', selectionStart)
  assert.ok(selectionStart >= 0 && selectionEnd > selectionStart)
  const selection = tenant.slice(selectionStart, selectionEnd)
  assert.match(selection, /workspaceUUID\.value = null/)
  assert.match(selection, /fetchWorkspaces\(uuid, \{ selectDefault: false \}\)/)
  assert.match(appLayout, /path === '\/organizations' \|\| path\.startsWith\('\/organizations\/'\)/)
  assert.match(appLayout, /void router\.replace\(`\/\$\{tenantStore\.orgUUID\}\/workspaces`\)/)
})

test('workspace trigger is borderless at rest, has no count, and filters lifecycle states honestly', () => {
  const workspacesStart = switcher.indexOf('const workspaces = computed')
  const workspacesEnd = switcher.indexOf('const workspaceLabel', workspacesStart)
  assert.ok(workspacesStart >= 0 && workspacesEnd > workspacesStart)
  assert.match(switcher.slice(workspacesStart, workspacesEnd), /\.filter\(isWorkspaceAvailable\)/)
  const triggerStart = switcher.indexOf('<button\n      ref="triggerRef"')
  const triggerEnd = switcher.indexOf('      @click="toggle"', triggerStart)
  assert.ok(triggerStart >= 0 && triggerEnd > triggerStart)
  const trigger = switcher.slice(triggerStart, triggerEnd)
  assert.match(trigger, /border-0/)
  assert.doesNotMatch(trigger, /border-(?:subtle|default|accent)/)
  assert.doesNotMatch(switcher, /\{\{\s*workspaces\.length\s*\}\}/)
  assert.match(switcher, /:disabled="workspaceUnavailable\(workspace\)"/)
  assert.match(switcher, /if \(!isWorkspaceUsable\(workspace\)\) return/)
  assert.match(switcher, /:tone="workspaceStatus\(workspace\) === 'Pending' \? 'warning' : 'muted'"/)
  assert.match(switcher, /isWorkspaceAvailable/)
  assert.match(switcher, /function workspaceStatus\(workspace: WorkspaceRow\): WorkspaceStatus/)
  assert.match(switcher, /type WorkspaceStatus = 'Ready' \| 'Pending' \| 'Unverified'/)
  assert.doesNotMatch(switcher, /Deleting|k-badge--danger/)
  assert.match(switcher, /No available workspaces in this organization\./)
})

test('workspace trigger keeps organization provenance visible and truthful', () => {
  assert.match(switcher, /const orgLabel = computed\(\(\) => \{[\s\S]*Choose organization/)
  assert.match(switcher, /const orgContextLabel = computed\(\(\) =>[\s\S]*Last known · unverified/)
  assert.match(switcher, /v-if="variant === 'horizontal'"[\s\S]*\{\{ orgContextLabel \}\}/)
  assert.match(switcher, /const workspaceTriggerLabel = computed\(\(\) =>[\s\S]*Organization provenance:/)
  assert.match(switcher, /:aria-label="workspaceTriggerLabel"/)
  assert.doesNotMatch(switcher, /Switch organization|organization selector|v-for="org in tenant\.orgs"/i)
})

test('workspace rows disambiguate duplicate names with real IDs and accessible labels', () => {
  assert.match(switcher, /const workspaceNameCounts = computed\(\(\) =>/)
  assert.match(switcher, /function workspaceNeedsDisambiguation\(workspace: WorkspaceRow\)/)
  assert.match(switcher, /function workspaceIdentifier\(workspace: WorkspaceRow\): string/)
  assert.match(switcher, /return `ID \$\{workspace\.uuid\.slice\(0, length\)\}`/)
  assert.match(switcher, /function workspaceOptionLabel\(workspace: WorkspaceRow\): string/)
  assert.match(switcher, /:aria-label="workspaceOptionLabel\(workspace\)"/)

  const optionLabelStart = switcher.indexOf('function workspaceOptionLabel(workspace: WorkspaceRow): string')
  const optionLabelEnd = switcher.indexOf('\n}', optionLabelStart)
  assert.ok(optionLabelStart >= 0 && optionLabelEnd > optionLabelStart)
  const optionLabel = switcher.slice(optionLabelStart, optionLabelEnd)
  assert.match(optionLabel, /\$\{workspace\.uuid\}/)
  assert.match(optionLabel, /\$\{workspaceStatus\(workspace\)\}/)

  const optionStart = switcher.indexOf('<button\n              v-for="workspace in filteredWorkspaces"')
  const optionEnd = switcher.indexOf('\n            </button>', optionStart)
  assert.ok(optionStart >= 0 && optionEnd > optionStart)
  const option = switcher.slice(optionStart, optionEnd)
  assert.match(option, /v-if="workspaceIdentifier\(workspace\)"/)
  assert.match(option, /\{\{ workspaceIdentifier\(workspace\) \}\}/)

  // The cached-authority warning belongs to the context header/error state;
  // repeating it in every row obscures the identifiers used to disambiguate
  // duplicate names.
  assert.doesNotMatch(option, /Last known · unverified/)
})

test('workspace trigger status dot requires verified context authority', () => {
  assert.match(switcher, /const contextAuthorityVerified = computed\(\(\) =>[\s\S]*orgLoadState\.value === 'ready'[\s\S]*workspaceLoadState\.value === 'ready'[\s\S]*!workspaceDataUnverified\.value/)
  assert.match(switcher, /const workspaceReady = computed\(\(\) =>[\s\S]*isWorkspaceUsable\(tenant\.activeWorkspace\)[\s\S]*contextAuthorityVerified\.value/)
  assert.match(switcher, /const workspaceTriggerWarning = computed\(\(\) => !!tenant\.workspaceUUID && !workspaceReady\.value\)/)
  assert.match(switcher, /v-if="workspaceReady"[\s\S]*v-else-if="workspaceTriggerWarning"/)
  assert.match(switcher, /const workspaceTriggerState = computed\(\(\) =>[\s\S]*last known and unverified[\s\S]*pending verification/)
})

test('workspace search is thresholded and clears its query when hidden', () => {
  const thresholdMatch = switcher.match(/const\s+([A-Z][A-Z0-9_]*SEARCH[A-Z0-9_]*)\s*=\s*(\d+)/)
  assert.ok(thresholdMatch, 'search visibility should have a named numeric threshold')
  const [, thresholdName, thresholdValue] = thresholdMatch
  assert.ok(Number(thresholdValue) > 0)

  const visibilityMatch = switcher.match(new RegExp(
    `const\\s+([A-Za-z_$][\\w$]*)\\s*=\\s*computed\\(\\(\\)\\s*=>\\s*(?:workspaces|availableWorkspaces)\\.value\\.length\\s*>\\s*${escapeRegExp(thresholdName)}`,
  ))
  assert.ok(visibilityMatch, 'the threshold must control visibility from the available workspace set')
  const [, visibilityName] = visibilityMatch

  const searchInputStart = switcher.indexOf('ref="searchRef"')
  assert.ok(searchInputStart >= 0)
  const searchWrapperStart = switcher.lastIndexOf('<div', searchInputStart)
  const searchWrapper = switcher.slice(searchWrapperStart, searchInputStart)
  assert.match(searchWrapper, new RegExp(`v-if="${escapeRegExp(visibilityName)}"`))

  const filteredStart = switcher.indexOf('const filteredWorkspaces = computed')
  const filteredEnd = switcher.indexOf('\n})', filteredStart)
  assert.ok(filteredStart >= 0 && filteredEnd > filteredStart)
  assert.match(switcher.slice(filteredStart, filteredEnd), new RegExp(`${escapeRegExp(visibilityName)}\\.value\\s*\\?\\s*search\\.value`))

  const visibilityWatchStart = switcher.indexOf(`watch(${visibilityName}`)
  const visibilityWatchEnd = switcher.indexOf('\n})', visibilityWatchStart)
  assert.ok(visibilityWatchStart >= 0 && visibilityWatchEnd > visibilityWatchStart)
  const visibilityWatch = switcher.slice(visibilityWatchStart, visibilityWatchEnd)
  assert.match(visibilityWatch, /(?:if \(!visible\)|if \(visible\) return)/)

  const clearOffset = visibilityWatch.indexOf("search.value = ''")
  const nextTickOffset = visibilityWatch.indexOf('nextTick()', clearOffset)
  const focusOffset = visibilityWatch.indexOf('focusInitialPanelControl()', nextTickOffset)
  const openGuardOffset = visibilityWatch.indexOf('if (!open.value) return', clearOffset)
  assert.ok(clearOffset >= 0, 'hiding search should clear its query')
  assert.ok(openGuardOffset > clearOffset, 'focus restoration should be gated on an open popover')
  assert.ok(nextTickOffset > openGuardOffset, 'focus restoration should wait for the hidden search to unmount')
  assert.ok(focusOffset > nextTickOffset, 'focus restoration should use focusInitialPanelControl after nextTick')
  assert.doesNotMatch(visibilityWatch.slice(0, clearOffset), /focusInitialPanelControl\(\)/)

  // Removing the search input must preserve focus ownership: only a search
  // owner, or focus that has already escaped the panel, may trigger recovery.
  // A focused in-panel action/control must not be displaced by the watcher.
  const searchFocusCapture = visibilityWatch.match(
    /(?:const|let)\s+([A-Za-z_$][\w$]*)\s*=\s*(?:document\.activeElement\s*===\s*searchRef\.value|searchRef\.value\s*===\s*document\.activeElement)/,
  )
  assert.ok(searchFocusCapture, 'the hidden-search watcher should capture whether Search owns focus')
  const [, searchFocusName] = searchFocusCapture
  assert.ok(visibilityWatch.indexOf(searchFocusCapture[0]) < clearOffset)

  const outsideFocusCapture = visibilityWatch.match(
    /(?:const|let)\s+([A-Za-z_$][\w$]*)\s*=\s*!.*contains\(document\.activeElement\)/,
  )
  assert.ok(outsideFocusCapture, 'the hidden-search watcher should detect focus outside the panel')
  const [, outsideFocusName] = outsideFocusCapture

  // The refocus gate must admit either ownership case. An equivalent inverse
  // guard is also valid, provided it returns only when neither case applies;
  // an outside-focus-only condition would steal no focus for a removed Search.
  const focusContext = visibilityWatch.slice(0, focusOffset)
  const positiveOwnership = new RegExp(
    `(?:${escapeRegExp(searchFocusName)}\\s*\\|\\|\\s*${escapeRegExp(outsideFocusName)}|${escapeRegExp(outsideFocusName)}\\s*\\|\\|\\s*${escapeRegExp(searchFocusName)})`,
  )
  const inverseOwnership = new RegExp(
    `(?:!\\s*${escapeRegExp(searchFocusName)}\\s*&&\\s*!\\s*${escapeRegExp(outsideFocusName)}|!\\s*${escapeRegExp(outsideFocusName)}\\s*&&\\s*!\\s*${escapeRegExp(searchFocusName)})[\\s\\S]*?return`,
  )
  const nearestIfStart = focusContext.lastIndexOf('if (')
  const nearestIf = focusContext.slice(nearestIfStart)
  const outsideOnlyFocusGate = new RegExp(`^if \\(` + escapeRegExp(outsideFocusName) + `\\s*\\)`)
  assert.ok(
    positiveOwnership.test(focusContext) || (inverseOwnership.test(focusContext) && !outsideOnlyFocusGate.test(nearestIf)),
    'refocus should be gated by Search ownership or focus outside the panel, never outside focus alone',
  )
})

test('workspace option badges omit Ready while Pending and Unverified remain accessible', () => {
  const optionStart = switcher.indexOf('<button\n              v-for="workspace in filteredWorkspaces"')
  const badgeStart = switcher.indexOf('<StatusBadge', optionStart)
  const badgeEnd = switcher.indexOf('\n              />', badgeStart)
  assert.ok(optionStart >= 0 && badgeStart > optionStart && badgeEnd > badgeStart)
  const badge = switcher.slice(badgeStart, badgeEnd)
  assert.match(badge, /v-if="workspaceStatus\(workspace\) !== 'Ready'"/)
  assert.match(badge, /workspaceStatus\(workspace\)/)
  assert.match(switcher, /if \(workspaceDataUnverified\.value\) return 'Unverified'/)
  assert.match(switcher, /return workspace\.clusterName \? 'Ready' : 'Pending'/)

  const optionLabelStart = switcher.indexOf('function workspaceOptionLabel(workspace: WorkspaceRow): string')
  const optionLabelEnd = switcher.indexOf('\n}', optionLabelStart)
  assert.ok(optionLabelStart >= 0 && optionLabelEnd > optionLabelStart)
  assert.match(switcher.slice(optionLabelStart, optionLabelEnd), /\$\{workspaceStatus\(workspace\)\}/)
  assert.match(switcher.slice(optionStart, badgeStart), /:aria-label="workspaceOptionLabel\(workspace\)"/)
})

test('app-access actions keep the canonical table edge padding', () => {
  assert.doesNotMatch(tenantSettingsPage, /<th v-if="canManageWs"[^>]*\bpr-0\b/)
  assert.doesNotMatch(tenantSettingsPage, /<td v-if="canManageWs"[^>]*\bpr-0\b/)
})

test('workspace popover links its trigger and panel for assistive technology', () => {
  assert.match(switcher, /:aria-controls=/)
})

test('workspace popover supports design.patterns.navigation-and-feedback keyboard navigation', () => {
  assert.match(switcher, /@keydown=/)
  assert.match(switcher, /ArrowDown|ArrowUp|Home|End/)
})

test('workspace popover enters enabled options from search and preserves text editing keys', () => {
  const keydownStart = switcher.indexOf('function onPanelKeydown(')
  const keydownEnd = switcher.indexOf('\n}\n\nwatch(open', keydownStart)
  assert.ok(keydownStart >= 0 && keydownEnd > keydownStart)
  const keydown = switcher.slice(keydownStart, keydownEnd)

  const searchNavigationStart = keydown.indexOf('if (event.target === searchRef.value)')
  const optionNavigationStart = keydown.indexOf("if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return")
  const searchNavigationEnd = keydown.indexOf('\n  }\n\n  // Keep other text fields', searchNavigationStart)
  assert.ok(searchNavigationStart >= 0 && searchNavigationEnd > searchNavigationStart && optionNavigationStart > searchNavigationEnd)
  const searchNavigation = keydown.slice(searchNavigationStart, searchNavigationEnd)
  assert.match(searchNavigation, /!showWorkspaceSearch\.value \|\| !\['ArrowDown', 'ArrowUp'\]\.includes\(event\.key\)/)
  assert.match(searchNavigation, /event\.preventDefault\(\)/)
  assert.match(searchNavigation, /focusWorkspaceOption\(event\.key === 'ArrowDown' \? 0 : options\.length - 1\)/)
  assert.doesNotMatch(searchNavigation, /ArrowLeft|ArrowRight|Home|End/)
  assert.ok(searchNavigation.lastIndexOf('return') > searchNavigation.indexOf('focusWorkspaceOption'))

  // Keyboard entry and ordinary option navigation must use the same enabled
  // option set, so pending/unverified rows can never receive focus.
  assert.match(switcher, /querySelectorAll<HTMLButtonElement>\('button\[role="option"\]:not\(:disabled\)'\)/)
  assert.match(keydown, /active\.getAttribute\('role'\) !== 'option'/)
  assert.match(keydown, /options\.indexOf\(active\)/)
  assert.match(keydown, /event\.key === 'Home'[\s\S]*focusWorkspaceOption\(0\)/)
  assert.match(keydown, /event\.key === 'End'[\s\S]*focusWorkspaceOption\(options\.length - 1\)/)
  assert.match(keydown, /event\.key === 'ArrowDown'[\s\S]*focusWorkspaceOption\(current < 0 \? 0 : current \+ 1\)/)
  assert.match(keydown, /else focusWorkspaceOption\(current < 0 \? options\.length - 1 : current - 1\)/)

  const editingGuard = keydown.indexOf('event.target instanceof HTMLInputElement')
  assert.ok(editingGuard >= 0 && editingGuard > searchNavigationStart)
  assert.match(keydown, /event\.target instanceof HTMLTextAreaElement/)
  assert.match(keydown, /event\.target\.isContentEditable/)

  const escapeStart = keydown.indexOf("if (event.key === 'Escape')")
  const escapeEnd = keydown.indexOf('\n  }', escapeStart)
  assert.ok(escapeStart >= 0 && escapeEnd > escapeStart)
  assert.match(keydown.slice(escapeStart, escapeEnd), /event\.preventDefault\(\)[\s\S]*event\.stopPropagation\(\)[\s\S]*close\(\{ restoreFocus: true \}\)/)
})

test('workspace popover opens on a selected or first enabled option with an actionable fallback', () => {
  const focusStart = switcher.indexOf('function focusInitialPanelControl()')
  const focusEnd = switcher.indexOf('\n}\n\nfunction onPanelKeydown', focusStart)
  assert.ok(focusStart >= 0 && focusEnd > focusStart)
  const focus = switcher.slice(focusStart, focusEnd)

  assert.match(focus, /if \(showWorkspaceSearch\.value && searchRef\.value\)/)
  assert.match(focus, /searchRef\.value\.focus\(\)/)
  assert.match(focus, /const options = workspaceOptions\(\)/)
  assert.match(focus, /const selected = options\.find\(\(option\) => option\.getAttribute\('aria-selected'\) === 'true'\)/)
  assert.match(focus, /const target = selected \?\? options\[0\]/)

  const createRef = switcher.match(/ref="([^"]*create[^"]*)"/i)
  assert.ok(createRef, 'the no-enabled-option fallback must retain the permitted creation control')
  assert.match(focus, new RegExp(`const create = ${escapeRegExp(createRef[1])}\\.value`))
  assert.match(focus, /create && !create\.disabled/)
  assert.match(focus, /target\?\.focus\(\)/)
  assert.match(focus, /panel\.querySelector<HTMLElement>\('button:not\(:disabled\), input:not\(:disabled\), \[href\]'\)/)
  assert.match(focus, /if \(!panel\.contains\(document\.activeElement\)\) panel\.focus\(\)/)

  const openStart = switcher.indexOf('watch(open, async (isOpen) =>')
  const openEnd = switcher.indexOf('\n})', openStart)
  assert.ok(openStart >= 0 && openEnd > openStart)
  const openWatch = switcher.slice(openStart, openEnd)
  assert.match(openWatch, /await nextTick\(\)/)
  assert.match(openWatch, /focusInitialPanelControl\(\)/)
  const focusCalls = openWatch.match(/focusInitialPanelControl\(\)/g) ?? []
  assert.equal(focusCalls.length, 2, 'first-load completion must move focus onto the newly available options')
  const initialFocusOffset = openWatch.indexOf('focusInitialPanelControl()')
  const ensureContextOffset = openWatch.indexOf('ensureContextLoaded()')
  const postLoadFocusOffset = openWatch.indexOf('focusInitialPanelControl()', ensureContextOffset)
  assert.ok(initialFocusOffset >= 0 && ensureContextOffset > initialFocusOffset && postLoadFocusOffset > ensureContextOffset)
})

test('workspace popover exposes truthful status semantics outside the options listbox', () => {
  const listboxStart = switcher.indexOf('role="listbox"')
  const loadingStart = switcher.indexOf('role="status" aria-live="polite"')
  const errorStart = switcher.indexOf('role="alert" aria-live="assertive"')
  const retryStart = switcher.indexOf('>\n              Retry', errorStart)
  const emptyStart = switcher.indexOf('No available workspaces in this organization.')
  assert.ok(listboxStart >= 0)
  assert.ok(loadingStart > listboxStart)
  assert.ok(errorStart > loadingStart)
  assert.ok(retryStart > errorStart)
  assert.ok(emptyStart > errorStart)
  assert.match(switcher, /role="listbox"[\s\S]*:aria-busy="contextLoading"/)
  assert.match(switcher, /:aria-controls="listboxId"/)
  assert.match(switcher, /class="min-h-0 flex-1 overflow-y-auto"/)
})

test('workspace popover distinguishes first-load and cached-refresh failures', () => {
  assert.match(switcher, /const orgListLoaded = computed\(\(\) => tenant\.orgListLoaded\)/)
  assert.match(switcher, /const hasCachedOrgRows = computed\(\(\) => tenant\.orgs\.length > 0\)/)
  assert.match(switcher, /const orgFirstLoadFailed = computed\(\(\) => orgLoadState\.value === 'error' && !orgListLoaded\.value\)/)
  assert.match(switcher, /const orgRefreshFailed = computed\(\(\) => orgLoadState\.value === 'error' && orgListLoaded\.value\)/)
  assert.match(switcher, /const hasWorkspaceCache = computed\(\(\) =>[\s\S]*Object\.prototype\.hasOwnProperty\.call\(tenant\.workspacesByOrg, tenant\.orgUUID\)/)
  assert.match(switcher, /const hasCachedWorkspaceRows = computed\(\(\) => workspaces\.value\.length > 0\)/)
  assert.match(switcher, /const workspaceFirstLoadFailed = computed\(\(\) => workspaceLoadState\.value === 'error' && !hasWorkspaceCache\.value\)/)
  assert.match(switcher, /const workspaceRefreshFailed = computed\(\(\) => workspaceLoadState\.value === 'error' && hasWorkspaceCache\.value\)/)
  assert.match(switcher, /tenant\.orgLoadState/)
  assert.match(switcher, /tenant\.orgError/)
  assert.match(switcher, /recoveryMessage\('Unable to load organizations'/)
  assert.match(switcher, /no verified organization list is available, so workspace switching is paused/)
  assert.match(switcher, /recoveryMessage\('Unable to load workspaces'/)
  assert.match(switcher, /last-known workspaces \(unverified\), so switching is paused/)
  assert.match(switcher, /last verified workspace list was empty, so switching is paused/)
  assert.match(switcher, /workspaceLoading && !hasCachedWorkspaceRows/)
  assert.match(switcher, /orgRefreshing && hasCachedOrgRows/)
  assert.match(switcher, /function retryOrganizations\(\)/)
  assert.match(switcher, /function retryWorkspaces\(\)/)
  assert.match(switcher, /async function retryContext\(\): Promise<void>/)
  const emptyStart = switcher.indexOf('workspaceCanShowEmpty && filteredWorkspaces.length === 0')
  const firstLoadStart = switcher.indexOf('workspaceFirstLoadFailed')
  assert.ok(emptyStart >= 0)
  assert.ok(firstLoadStart >= 0 && firstLoadStart < emptyStart)
  assert.match(switcher, /const workspaceSwitchingBlocked = computed\(\(\) =>[\s\S]*orgAuthorityUnverified\.value[\s\S]*workspaceLoadState\.value === 'error'/)
  assert.match(switcher, /if \(workspaceUnavailable\(workspace\)\) return/)
})

test('cached authority failures keep the active context and disable stale options', () => {
  assert.match(switcher, /const workspaceDataUnverified = computed\(\(\) =>[\s\S]*orgFirstLoadFailed\.value[\s\S]*orgAuthorityUnverified\.value[\s\S]*workspaceRefreshFailed\.value/)
  assert.match(switcher, /const orgContextLabel = computed\(\(\) =>[\s\S]*Last known · unverified/)
  assert.match(switcher, /workspaceIdentifier\(workspace\)/)
  assert.doesNotMatch(switcher, /Last known · unverified[^\n]*workspaceIdentifier\(workspace\)/)
  assert.match(switcher, /if \(orgAuthorityUnverified\.value\) return 'Organization data is last known and unverified\. Retry before switching\.'/)
  assert.match(switcher, /if \(workspaceRefreshFailed\.value\) return 'Workspace data is last known and unverified\. Retry before switching\.'/)
  assert.match(switcher, /:disabled="workspaceUnavailable\(workspace\)"/)
  assert.match(switcher, /:aria-disabled="workspaceUnavailable\(workspace\)"/)

  const organizationRecoveryStart = switcher.indexOf('const organizationRefreshMessage = computed')
  const organizationRecoveryEnd = switcher.indexOf('\n)', organizationRecoveryStart)
  assert.ok(organizationRecoveryStart >= 0 && organizationRecoveryEnd > organizationRecoveryStart)
  const organizationRecovery = switcher.slice(organizationRecoveryStart, organizationRecoveryEnd)
  assert.match(organizationRecovery, /last-known organization \(unverified\)/i)
  assert.match(organizationRecovery, /workspace switching is paused/i)

  const workspaceRecoveryStart = switcher.indexOf('const workspaceRefreshMessage = computed')
  const workspaceRecoveryEnd = switcher.indexOf('\n)', workspaceRecoveryStart)
  assert.ok(workspaceRecoveryStart >= 0 && workspaceRecoveryEnd > workspaceRecoveryStart)
  const workspaceRecovery = switcher.slice(workspaceRecoveryStart, workspaceRecoveryEnd)
  assert.match(workspaceRecovery, /last-known workspaces \(unverified\)/i)
  assert.match(workspaceRecovery, /switching is paused/i)

  const organizationRefreshBlockStart = switcher.indexOf('<div v-if="orgRefreshFailed"')
  const organizationRefreshBlockEnd = switcher.indexOf('\n          </div>', organizationRefreshBlockStart)
  assert.ok(organizationRefreshBlockStart >= 0 && organizationRefreshBlockEnd > organizationRefreshBlockStart)
  assert.match(switcher.slice(organizationRefreshBlockStart, organizationRefreshBlockEnd), /organizationRefreshMessage[\s\S]*@click="retryOrganizations"/)

  const workspaceRefreshBlockStart = switcher.indexOf('<div v-else-if="workspaceRefreshFailed"')
  const workspaceRefreshBlockEnd = switcher.indexOf('\n          </div>', workspaceRefreshBlockStart)
  assert.ok(workspaceRefreshBlockStart >= 0 && workspaceRefreshBlockEnd > workspaceRefreshBlockStart)
  assert.match(switcher.slice(workspaceRefreshBlockStart, workspaceRefreshBlockEnd), /workspaceRefreshMessage[\s\S]*@click="retryWorkspaces"/)
})

test('workspace popover keeps AA contrast tokens and coarse-pointer targets', () => {
  assert.doesNotMatch(switcher, /#[0-9a-f]{3,8}/i)
  assert.match(switcher, /text-text-secondary/)
  assert.match(switcher, /placeholder:text-text-secondary/)
  assert.match(switcher, /focus-visible:ring-2 focus-visible:ring-accent/)
  assert.match(switcher, /<StatusBadge[\s\S]*?:status="workspaceStatus\(workspace\)"[\s\S]*?:tone="workspaceStatus\(workspace\) === 'Pending' \? 'warning' : 'muted'"/)
  assert.match(switcher, /@media \(pointer: coarse\)/)
  assert.match(switcher, /min-height: 44px/)
  assert.match(switcher, /workspace-switcher-trigger--compact/)
})

test('workspace popover returns focus to its trigger on close', () => {
  assert.match(popover, /focus\(\)/)
  const chooseStart = switcher.indexOf('function chooseWorkspace(')
  const chooseEnd = switcher.indexOf('\n}', chooseStart)
  const createCloseStart = switcher.indexOf('function closeCreateWorkspace()')
  const createCloseEnd = switcher.indexOf('\n}', createCloseStart)
  assert.ok(chooseStart >= 0 && chooseEnd > chooseStart)
  assert.ok(createCloseStart >= 0 && createCloseEnd > createCloseStart)
  assert.match(switcher.slice(chooseStart, chooseEnd), /close\(\{ restoreFocus: true \}\)/)
  assert.match(switcher.slice(createCloseStart, createCloseEnd), /triggerRef\.value\?\.focus\(\)/)
})

test('workspace selection redirects only after a successful different-workspace switch', () => {
  const chooseStart = switcher.indexOf('function chooseWorkspace(')
  const chooseEnd = switcher.indexOf('\n}\n\nfunction openCreateWorkspace', chooseStart)
  assert.ok(chooseStart >= 0 && chooseEnd > chooseStart)
  const choose = switcher.slice(chooseStart, chooseEnd)
  assert.match(choose, /if \(!isWorkspaceUsable\(workspace\)\) return/)
  assert.match(choose, /const changed = workspace\.uuid !== tenant\.workspaceUUID/)
  assert.match(choose, /close\(\{ restoreFocus: true \}\)/)
  assert.match(choose, /if \(!changed\) return/)
  assert.match(choose, /router\.push\(\{ name: 'dashboard', params: \{ orgID: workspace\.orgUUID, workspaceID: workspace\.uuid \} \}\)/)
})

test('workspace transition tokens are monotonic and stale completions cannot clear the current switch', () => {
  assert.match(tenant, /const workspaceTransitionToken = ref<number \| null>\(null\)/)
  assert.match(tenant, /let workspaceTransitionSequence = 0/)
  assert.match(tenant, /const token = \+\+workspaceTransitionSequence/)
  assert.match(tenant, /workspaceTransitionToken\.value = token/)
  const endStart = tenant.indexOf('function endWorkspaceTransition(token: number): void')
  const endEnd = tenant.indexOf('\n  }', endStart)
  assert.ok(endStart >= 0 && endEnd > endStart)
  const end = tenant.slice(endStart, endEnd)
  assert.match(end, /if \(workspaceTransitionToken\.value !== token\) return/)
  assert.match(end, /workspaceTransitionToken\.value = null/)
  assert.match(tenant, /const workspaceTransitioning = computed\(\(\) => workspaceTransitionToken\.value !== null\)/)
  assert.match(tenant, /workspaceTransitionToken,\s*workspaceTransitioning/)
})

test('workspace selection fences dashboard navigation with its own transition token', () => {
  const chooseStart = switcher.indexOf('async function chooseWorkspace(')
  const chooseEnd = switcher.indexOf('\n}\n\nfunction openCreateWorkspace', chooseStart)
  assert.ok(chooseStart >= 0 && chooseEnd > chooseStart)
  const choose = switcher.slice(chooseStart, chooseEnd)
  const invalid = choose.indexOf('if (!isWorkspaceUsable(workspace)) return')
  const changed = choose.indexOf('const changed = workspace.uuid !== tenant.workspaceUUID')
  const unchanged = choose.indexOf('if (!changed) return')
  const begin = choose.indexOf('const transitionToken = tenant.beginWorkspaceTransition()')
  const replace = choose.indexOf("await router.push({ name: 'dashboard', params: { orgID: workspace.orgUUID, workspaceID: workspace.uuid } })")
  const finallyBlock = choose.indexOf('finally {')
  assert.ok(invalid >= 0 && changed > invalid)
  assert.ok(unchanged >= 0 && begin > unchanged)
  assert.ok(replace > begin && finallyBlock > replace)
  assert.match(choose, /try \{[\s\S]*await router\.push\(\{ name: 'dashboard', params: \{ orgID: workspace\.orgUUID, workspaceID: workspace\.uuid \} \}\)[\s\S]*finally \{[\s\S]*tenant\.endWorkspaceTransition\(transitionToken\)/)
})

test('workspace transition shell suppresses the slot before delayed status and settled errors', () => {
  assert.match(appLayout, /const WORKSPACE_TRANSITION_INDICATOR_DELAY_MS = 200/)
  assert.match(appLayout, /workspaceTransitionTimer = setTimeout\([\s\S]*WORKSPACE_TRANSITION_INDICATOR_DELAY_MS/)
  assert.match(appLayout, /if \(tenantStore\.workspaceTransitionToken === token\)/)
  assert.match(appLayout, /clearTimeout\(workspaceTransitionTimer\)/)
  assert.match(appLayout, /onUnmounted\([\s\S]*clearWorkspaceTransitionTimer\(\)/)
  assert.match(appLayout, /Switching workspace…/)

  const slotStart = appLayout.indexOf('<div :key="auth.clusterName ?? \'unauth\'"')
  const transition = appLayout.indexOf('v-if="tenantStore.workspaceTransitioning"', slotStart)
  const wizard = appLayout.indexOf('<FirstWorkspaceWizard v-else-if="showWorkspaceWizard" />', slotStart)
  const pending = appLayout.indexOf('<div v-else-if="showWorkspacePending"', slotStart)
  const routedSlot = appLayout.indexOf('<slot v-else />', slotStart)
  assert.ok(slotStart >= 0 && transition > slotStart)
  assert.ok(wizard > transition && pending > wizard && routedSlot > pending)

  const pendingBranch = appLayout.slice(pending, routedSlot)
  assert.match(pendingBranch, /workspacePendingTitle/)
  assert.match(pendingBranch, /v-if="tenantStore\.workspaceLoadState === 'error'/)
  assert.doesNotMatch(pendingBranch, /workspaceTransitionTimer|showWorkspaceTransitionIndicator/)
})

test('workspace hydration defers transient copy and does not call an unresolved read provisioning', () => {
  assert.match(appLayout, /import \{ useDelayedLoading \} from '@\/portalkit\/useDelayedLoading'/)
  assert.match(appLayout, /const showWorkspacePendingIndicator = useDelayedLoading\(showWorkspacePending\)/)
  assert.match(appLayout, /tenantStore\.workspaceLoadState === 'error' \|\| showWorkspacePendingIndicator\.value/)
  assert.match(appLayout, /if \(!tenantStore\.workspaceSelectionHydrated\) return 'Loading workspace…'/)
  assert.match(appLayout, /return 'Workspace is still provisioning'/)
  assert.match(appLayout, /v-else-if="tenantStore\.workspaceSelectionHydrated"/)
})

test('provider frames gate APIExport providers on an authoritative workspace binding', () => {
  assert.match(providerFrame, /const isBuiltinProvider = computed/)
  assert.match(providerFrame, /!!p && !!p\.serving\?\.ui\?\.builtinRoute/)
  assert.match(providerFrame, /const requiresBinding = computed/)
  assert.match(providerFrame, /!isBuiltinProvider\.value/)
  assert.match(providerFrame, /p\.export\?\.name \|\| p\.export\?\.path/)
  assert.match(providerFrame, /!!p\.serving\?\.ui && !isBuiltinProvider\.value/)
  assert.match(providerFrame, /providers\.bindingsLoadState === 'ready'/)
  assert.match(providerFrame, /providers\.bindingsWorkspace === tenant\.workspaceUUID/)
  assert.match(providerFrame, /providers\.bindingsOrgUUID === tenant\.orgUUID/)
  assert.match(providerFrame, /providers\.isEnabled\(props\.providerName\)/)
  assert.match(providerFrame, /const accessAllowed = computed/)
  assert.match(providerFrame, /!!entry\.value\.serving\?\.ui/)
  assert.match(providerFrame, /v-if="accessActive"[\s\S]*ref="mountRef"/)
  assert.match(providerFrame, /const accessActive = computed\(\(\) => accessAllowed\.value \|\| accessHeld\.value\)/)
  assert.match(providerFrame, /clearMountedElement\(\)/)
  assert.match(providerFrame, /not enabled in this workspace/)
  assert.match(providerFrame, /:to="scopePath\('\/'\)"[\s\S]*>Dashboard<\/router-link>/)
  assert.match(providerFrame, /:to="scopePath\('\/providers'\)"[\s\S]*>Providers<\/router-link>/)
})

test('provider catalog and binding checks have finite loading, missing, error, and retry states', () => {
  assert.match(providerFrame, /const catalogLoading = computed/)
  assert.match(providerFrame, /const catalogError = computed/)
  assert.match(providerFrame, /const catalogMissing = computed/)
  assert.match(providerFrame, /Failed to load provider catalog/)
  assert.match(providerFrame, /<InlineNotification\b[^>]*@action="retryCatalog"/)
  assert.match(providerFrame, /Provider <code class="font-mono text-text-secondary">\{\{ props\.providerName \}\}<\/code> is not available/)
  assert.match(providerFrame, /<LoadingSkeleton v-else-if="bindingChecking && !accessHeld" label="Checking provider access…" tabs/)
  assert.match(providerFrame, /Could not check provider access/)
  assert.match(providerFrame, /<InlineNotification\b[^>]*@action="retryBindings"/)
  assert.match(providerFrame, /This provider does not publish a portal UI\./)
  assert.match(providerFrame, /loadState\.value !== 'ready'/)
  assert.match(providersStore, /const bindingsLoadState = ref<ProviderBindingsLoadState>\('idle'\)/)
  assert.match(providersStore, /const bindingsError = ref<string \| null>\(null\)/)
  assert.match(providersStore, /const bindingsRequestWorkspaceUUID = ref<string \| null>\(null\)/)
  assert.match(providersStore, /bindingsLoadState\.value = 'loading'/)
  assert.match(providersStore, /bindingsLoadState\.value = 'ready'/)
  assert.match(providersStore, /bindingsLoadState\.value = 'error'/)
  assert.match(providersStore, /if \(requestSequence !== bindingRequestSequence\) return/)
})

test('provider hard refresh waits for the hydrated AppLayout mount outlet', () => {
  const mountWatchStart = providerFrame.indexOf('// Mount only after both catalog and workspace access are settled.')
  const mountWatchEnd = providerFrame.indexOf('// Theme / token / sub-route changes', mountWatchStart)
  assert.ok(mountWatchStart >= 0 && mountWatchEnd > mountWatchStart)
  const mountWatch = providerFrame.slice(mountWatchStart, mountWatchEnd)

  // The outlet ref is one of the per-key watch sources.
  assert.match(mountWatch, /^\s+mountRef,$/m)
  assert.match(mountWatch, /async \(\[name, ready, allowed, mount\]\) =>/)
  assert.match(mountWatch, /if \(!name \|\| !ready \|\| !allowed \|\| !mount\) return/)
  assert.match(mountWatch, /await loadAndMount\(name, entry\.value\?\.version, mount\)/)

  const loaderStart = providerFrame.indexOf('async function loadAndMount(')
  const loaderEnd = providerFrame.indexOf('\n}\n\nfunction pushContext', loaderStart)
  assert.ok(loaderStart >= 0 && loaderEnd > loaderStart)
  const loader = providerFrame.slice(loaderStart, loaderEnd)
  assert.match(loader, /mount: HTMLDivElement/)
  assert.equal((loader.match(/mountRef\.value !== mount/g) ?? []).length, 2)
})

test('provider mount chain can shrink wide provider content into its local overflow boundary', () => {
  assert.match(providerFrame, /<div\b[^>]*class="flex h-full min-h-0 min-w-0 flex-col"[^>]*>/)
  assert.match(providerFrame, /ref="mountRef"[\s\S]*class="min-h-0 min-w-0 flex-1"/)
})

test('provider binding reads and disables ignore stale tenant work', () => {
  const refreshStart = providersStore.indexOf('async function refreshBindings()')
  const refreshEnd = providersStore.indexOf('\n\n  // enable hits', refreshStart)
  assert.ok(refreshStart >= 0 && refreshEnd > refreshStart)
  const refresh = providersStore.slice(refreshStart, refreshEnd)
  const refreshCatchStart = refresh.indexOf('} catch (e: unknown)')
  assert.ok(refreshCatchStart >= 0)
  const refreshCatch = refresh.slice(refreshCatchStart)
  assert.match(refreshCatch, /requestSequence !== bindingRequestSequence/)
  assert.match(refreshCatch, /sameTenantSelection\(t, readTenantSelection\(\)\)/)
  assert.match(refreshCatch, /if \(requestSequence !== bindingRequestSequence\) return/)
  assert.match(refreshCatch, /if \(!sameTenantSelection\(t, readTenantSelection\(\)\)\) return/)
  assert.match(refreshCatch, /bindingsLoadState\.value = 'error'/)
  assert.match(refreshCatch, /throw e/)

  const enableStart = providersStore.indexOf('async function enable(')
  const enableEnd = providersStore.indexOf('\n\n  // Capture the host', enableStart)
  assert.ok(enableStart >= 0 && enableEnd > enableStart)
  const enable = providersStore.slice(enableStart, enableEnd)
  assert.match(enable, /const enableRequestGeneration = \(enableRequestGenerations\.get\(p\.name\) \?\? 0\) \+ 1/)
  assert.match(enable, /enableRequestGenerations\.set\(p\.name, enableRequestGeneration\)/)
  assert.match(enable, /enableRequestGenerations\.get\(p\.name\) === enableRequestGeneration/)
  assert.doesNotMatch(enable, /bindingRequestSequence/)
  assert.match(enable, /await refreshBindings\(\)/)
  assert.match(enable, /catch \(e: unknown\)[\s\S]*if \(!isCurrentEnable\(\)\) return[\s\S]*throw e/)

  const disableStart = providersStore.indexOf('async function disable(')
  const disableEnd = providersStore.indexOf('\n\n  function byName', disableStart)
  assert.ok(disableStart >= 0 && disableEnd > disableStart)
  const disable = providersStore.slice(disableStart, disableEnd)
  assert.ok(disable.indexOf('const t = readTenantSelection()') < disable.indexOf('const bindingName ='))
  assert.match(disable, /bindingsLoadState\.value === 'ready'/)
  assert.match(disable, /bindingsOrgUUID\.value === t\.orgUUID/)
  assert.match(disable, /bindingsWorkspace\.value === t\.workspaceUUID/)
  assert.match(disable, /bindingsRequestOrgUUID\.value === t\.orgUUID/)
  assert.match(disable, /bindingsRequestWorkspaceUUID\.value === t\.workspaceUUID/)
  assert.match(disable, /const disableRequestGeneration = \(disableRequestGenerations\.get\(p\.name\) \?\? 0\) \+ 1/)
  assert.match(disable, /disableRequestGenerations\.set\(p\.name, disableRequestGeneration\)/)
  assert.match(disable, /disableRequestGenerations\.get\(p\.name\) === disableRequestGeneration/)
  assert.doesNotMatch(disable, /bindingRequestSequence/)
  assert.match(disable, /sameTenantSelection\(t, readTenantSelection\(\)\)/)
  assert.match(disable, /const res = await authFetch\(url, \{ method: 'POST', tenant: true \}\)/)
  assert.match(disable, /if \(!isCurrentDisable\(\)\) return/)
  assert.match(disable, /await refreshBindings\(\)/)
  assert.match(disable, /catch \(e: unknown\)[\s\S]*if \(!isCurrentDisable\(\)\) return[\s\S]*throw e/)
})

test('provider mutations keep per-provider generations and always resync after writes', () => {
  assert.match(providersStore, /const enableRequestGenerations = new Map<string, number>\(\)/)
  assert.match(providersStore, /const disableRequestGenerations = new Map<string, number>\(\)/)
  assert.match(providersStore, /let providerActionEpoch = 0/)

  const resetStart = providersStore.indexOf('function resetForOrganization()')
  const resetEnd = providersStore.indexOf('\n\n  async function load', resetStart)
  assert.ok(resetStart >= 0 && resetEnd > resetStart)
  const reset = providersStore.slice(resetStart, resetEnd)
  assert.match(reset, /providerActionEpoch\+\+/)
  assert.match(reset, /enableRequestGenerations\.clear\(\)/)
  assert.match(reset, /disableRequestGenerations\.clear\(\)/)

  const refreshStart = providersStore.indexOf('async function refreshBindings()')
  const refreshEnd = providersStore.indexOf('\n\n  // enable hits', refreshStart)
  const refresh = providersStore.slice(refreshStart, refreshEnd)
  assert.doesNotMatch(refresh, /bindingsLoadState\.value === 'loading'[\s\S]*return/)

  const enableStart = providersStore.indexOf('async function enable(')
  const enableEnd = providersStore.indexOf('\n\n  // Capture the host', enableStart)
  const enable = providersStore.slice(enableStart, enableEnd)
  const disableStart = providersStore.indexOf('async function disable(')
  const disableEnd = providersStore.indexOf('\n\n  function byName', disableStart)
  const disable = providersStore.slice(disableStart, disableEnd)
  assert.match(enable, /sameTenantSelection\(t, readTenantSelection\(\)\)/)
  assert.match(disable, /sameTenantSelection\(t, readTenantSelection\(\)\)/)
  assert.match(enable, /await refreshBindings\(\)/)
  assert.match(disable, /await refreshBindings\(\)/)
})

test('the tenant bridge clears the old cluster while no workspace is selected', () => {
  const bridgeStart = app.indexOf('watch(\n  () => tenant.activeWorkspace?.clusterName')
  const bridgeEnd = app.indexOf('\n)\n\n// Side-menu enabled set', bridgeStart)
  assert.ok(bridgeStart >= 0 && bridgeEnd > bridgeStart)
  const bridge = app.slice(bridgeStart, bridgeEnd)
  assert.match(bridge, /auth\.setClusterName\(cluster \?\? null\)/)
  assert.match(app, /tenant\.workspaceMode, tenant\.workspaceSelectionHydrated, tenant\.workspaceLoadState/)
  assert.match(app, /\(\[, mode, hydrated\]\) =>/)
  assert.doesNotMatch(app, /\(\[mode, hydrated\]\) =>/)
  assert.match(app, /if \(mode === 'organization' \|\| hydrated\)/)
})

test('workspace-scoped content stays fenced while the selected workspace is pending', () => {
  const wizardStart = appLayout.indexOf('const showWorkspaceWizard = computed')
  const wizardEnd = appLayout.indexOf('\n})\n\n// An explicit organization switch', wizardStart)
  assert.ok(wizardStart >= 0 && wizardEnd > wizardStart)
  const wizard = appLayout.slice(wizardStart, wizardEnd)
  assert.match(wizard, /activeWorkspace\?\.clusterName/)
  assert.match(appLayout, /workspaceSelectionHydrated/)
  assert.match(appLayout, /activeWorkspaceUsable/)
})

test('workspace selection persistence distinguishes org-only mode from first-login bootstrap', () => {
  assert.match(tenant, /workspaceMode\?: 'workspace' \| 'organization'/)
  assert.match(tenant, /workspaceMode\.value = 'organization'/)
  assert.match(tenant, /selectDefault: workspaceMode\.value !== 'organization'/)
  assert.match(tenant, /workspaceSelectionHydrated/)
  assert.match(tenant, /if \(workspaceMode\.value === 'organization'\) \{\s*workspaceUUID\.value = null/)
  assert.match(tenant, /if \(targetOrgUUID === orgUUID\.value\) \{[\s\S]*workspaceMode\.value = 'workspace'[\s\S]*workspaceUUID\.value = created\.uuid/)
})

test('created organizations and persisted org-only context never trigger first-login takeover', () => {
  const createStart = tenant.indexOf('async function createOrg(')
  const createEnd = tenant.indexOf('\n\n  async function createWorkspace', createStart)
  assert.ok(createStart >= 0 && createEnd > createStart)
  const create = tenant.slice(createStart, createEnd)
  assert.match(create, /await fetchOrgs\(\)/)
  assert.match(create, /await selectOrganization\(created\.uuid\)/)
  assert.doesNotMatch(create, /selectOrg\(created\.uuid\)/)

  const persistedStart = tenant.indexOf('function loadPersisted()')
  const persistedEnd = tenant.indexOf('\n\nfunction savePersisted', persistedStart)
  assert.ok(persistedStart >= 0 && persistedEnd > persistedStart)
  const persisted = tenant.slice(persistedStart, persistedEnd)
  assert.match(persisted, /parsed\.workspaceMode === 'organization' \|\|\s*\(orgUUID !== null && storedWorkspaceUUID === null\)/)
  assert.match(persisted, /if \(!raw\) return \{ orgUUID: null, workspaceUUID: null, workspaceMode: 'workspace' \}/)

  const bootstrapStart = tenant.indexOf('async function bootstrap()')
  const bootstrapEnd = tenant.indexOf('\n\n  // ===== org-level CRUD =====', bootstrapStart)
  assert.ok(bootstrapStart >= 0 && bootstrapEnd > bootstrapStart)
  const bootstrap = tenant.slice(bootstrapStart, bootstrapEnd)
  assert.match(bootstrap, /if \(orgUUID\.value && workspaceMode\.value === 'organization'\) \{[\s\S]*bootstrapState\.value = 'ready'/)
  assert.match(bootstrap, /bootstrapState\.value = 'provisioning'/)
})

test('provider catalog resets and fences late org-scoped responses', () => {
  const providers = fs.readFileSync(path.join(portalSrc, 'stores/providers.ts'), 'utf8')
  assert.match(app, /providers\.resetForOrganization\(\)/)
  assert.match(providers, /function resetForOrganization\(\)/)
  assert.match(providers, /catalogRequestSequence/)
  assert.match(providers, /clearBindings\(\)/)
  assert.match(providers, /readTenantSelection\(\)\.orgUUID !== targetOrgUUID/)
  const loadStart = providers.indexOf('async function load(')
  const loadEnd = providers.indexOf('\n\n  // refreshBindings', loadStart)
  assert.ok(loadStart >= 0 && loadEnd > loadStart)
  const load = providers.slice(loadStart, loadEnd)
  assert.match(load, /headers: targetOrgUUID \? \{ 'X-Railgrid-Org': targetOrgUUID \} : undefined/)
  assert.doesNotMatch(load, /tenant:\s*true/)
})

test('organization rows use native list and button semantics', () => {
  assert.match(organizationsPage, /<ul v-else[^>]*aria-label="Organizations"/)
  assert.match(organizationsPage, /<li v-for="org in tenant\.orgs"/)
  assert.doesNotMatch(organizationsPage, /role="listbox"/)
  assert.doesNotMatch(organizationsPage, /role="option"/)
  assert.match(organizationsPage, /:aria-pressed="tenant\.orgUUID === org\.uuid"/)
})

test('anchored popovers close safely and follow async panel size changes', () => {
  assert.match(popover, /if \(!open\.value\) return/)
  assert.match(popover, /event\.key === 'Tab'/)
  assert.match(popover, /focusin/)
  assert.match(popover, /ResizeObserver/)
  assert.match(popover, /observePanelResize/)
})

test('fixed account popover closes on Tab fallback and tracks async height', () => {
  assert.match(accountMenu, /event\.key !== 'Tab'/)
  assert.match(accountMenu, /deferredTabClose = setTimeout/)
  assert.match(accountMenu, /ResizeObserver/)
  assert.match(accountMenu, /function observePanelResize\(\)/)
  assert.match(accountMenu, /positionPopover\(\)/)
  assert.match(accountMenu, /if \(!isOpen\.value \|\| disposed\) return/)
})

test('pending workspace shell leaves workspace-optional routes reachable', () => {
  const pendingStart = appLayout.indexOf('const showWorkspacePending = computed')
  const pendingEnd = appLayout.indexOf('\n})\n\n// An explicit organization switch', pendingStart)
  assert.ok(pendingStart >= 0 && pendingEnd > pendingStart)
  const pending = appLayout.slice(pendingStart, pendingEnd)
  assert.match(pending, /path === '\/settings' \|\| path\.startsWith\('\/settings\/'\)/)
  assert.match(pending, /path === '\/providers'/)
  assert.match(pending, /path === '\/organizations' \|\| path\.startsWith\('\/organizations\/'\)/)
})

test('provider route links and sub-navigation toggles are sibling controls', () => {
  const linkBodies = [...appLayout.matchAll(/<router-link\b[\s\S]*?<\/router-link>/g)].map(([body]) => body)
  assert.ok(linkBodies.length > 0)
  assert.ok(linkBodies.some((body) => body.includes(':to="item.to"')))
  for (const body of linkBodies) assert.doesNotMatch(body, /<button\b/)
  assert.equal((appLayout.match(/@click="toggleNavGroup\('item:/g) ?? []).length, 2)
  assert.equal((appLayout.match(/<div\n\s+class="(?:group\/nav )?flex h-8 items-center rounded-md text-xs font-medium/g) ?? []).length, 2)
})

test('collapsed provider links expose their label on the interactive link', () => {
  const verticalStart = appLayout.indexOf('<!-- Scrollable nav region.')
  const verticalEnd = appLayout.indexOf('</aside>', verticalStart)
  assert.ok(verticalStart >= 0 && verticalEnd > verticalStart)
  const vertical = appLayout.slice(verticalStart, verticalEnd)
  const providerLinks = [...vertical.matchAll(/<router-link\b[\s\S]*?:to="item\.to"[\s\S]*?<\/router-link>/g)]
    .map(([body]) => body)
    .filter(body => !body.includes('v-for="item in filteredStaticNavItems"'))
  assert.equal(providerLinks.length, 2)
  for (const link of providerLinks) assert.match(link, /:aria-label="effectiveSidebarExpanded \? undefined : item\.label"/)
  assert.match(vertical, /:aria-label="effectiveSidebarExpanded \? undefined : addonsNavItem\.label"/)
  assert.match(vertical, /:aria-label="effectiveSidebarExpanded \? undefined : settingsNavItem\.label"/)
})

test('Add-ons and Settings sit in Workspace after Work in every shell layout', () => {
  assert.match(appLayout, /const staticNavItems = computed<NavItem\[\]>\(\(\) => \[\s*\{ label: 'Home', to: scopePath\('\/'\), icon: Home, exact: true \},\s*\{\s*label: 'Threads'/)
  assert.match(appLayout, /const addonsNavItem = computed<NavItem>\(\(\) => \(\{ label: 'Add-ons', to: scopePath\('\/providers'\), icon: Puzzle, exact: true \}\)\)/)
  assert.match(appLayout, /const settingsNavItem = computed<NavItem>\(\(\) => \(\{[\s\S]*?label: 'Settings'[\s\S]*?\/settings\/workspaces[\s\S]*?\}\)\)/)
  assert.match(appLayout, /items: \[\.\.\.staticNavItems\.value, addonsNavItem\.value, settingsNavItem\.value\]/)

  const verticalStatic = appLayout.indexOf('v-for="item in filteredStaticNavItems"')
  const verticalWork = appLayout.indexOf('v-for="item in filteredWorkNavItems"', verticalStatic)
  const verticalWorkspace = appLayout.indexOf('v-for="item in filteredWorkspaceProviderNavItems"', verticalWork)
  const verticalAddons = appLayout.indexOf(':to="addonsNavItem.to"', verticalWorkspace)
  const verticalSettings = appLayout.indexOf(':to="settingsNavItem.to"', verticalAddons)
  assert.ok(
    verticalStatic >= 0
    && verticalWork > verticalStatic
    && verticalWorkspace > verticalWork
    && verticalAddons > verticalWorkspace
    && verticalSettings > verticalAddons,
  )
})

test('deleted account/context components have no source references or stale profile event', () => {
  const files = []
  function visit(dir) {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      if (entry.name === 'node_modules' || entry.name === 'dist') continue
      const absolute = path.join(dir, entry.name)
      if (entry.isDirectory()) visit(absolute)
      else if (/\.(vue|ts|mjs)$/.test(entry.name)) files.push(absolute)
    }
  }
  visit(portalSrc)
  const source = files
    .filter((file) => file !== new URL(import.meta.url).pathname)
    .map((file) => fs.readFileSync(file, 'utf8'))
    .join('\n')
  assert.doesNotMatch(source, /TenantContextChip|UserProfileModal|@profile|emit\(['"]profile/)
})
