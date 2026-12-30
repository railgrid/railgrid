import { describe, expect, it } from 'vitest'
import chatMessageSrc from './ChatMessage.vue?raw'
import agentChatSrc from './AgentChat.vue?raw'
import threadsWorkspaceSrc from './ThreadsWorkspace.vue?raw'

describe('ChatMessage and AgentChat self bubble wiring', () => {
  it('defaults isSelf to false and forwards user-only :self to AIConversationTurn', () => {
    expect(chatMessageSrc).toContain('isSelf?: boolean')
    expect(chatMessageSrc).toContain('isSelf: false')
    expect(chatMessageSrc).toContain(':self="message.role === \'user\' && isSelf"')
  })

  it('wires useWorkspaceDirectory, rbacIdentity enrichment, isSelf, and directory-aware authorLabel in AgentChat', () => {
    expect(agentChatSrc).toContain("import { useWorkspaceDirectory } from '@portal/portalkit/workspaceDirectory'")
    expect(agentChatSrc).toContain('const directory = useWorkspaceDirectory(() => liveCtx.value)')
    expect(agentChatSrc).toContain('const currentUserWithRbac = computed(')
    expect(agentChatSrc).toContain('enrichUserWithDirectory(user.value, directoryMembers.value)')
    expect(agentChatSrc).toContain('authorLabel(creator, currentUserWithRbac.value, directoryMembers.value)')
    expect(agentChatSrc).toContain('isSessionCreator(activeSessionCreatedBy.value, currentUserWithRbac.value)')
    expect(agentChatSrc).toContain(
      ":is-self=\"message.role === 'user' && isOwnMessageAuthor(message.actorID, currentUserWithRbac, { visibility: activeSessionVisibility, optimistic: message.optimistic })\"",
    )
    expect(agentChatSrc).toContain(
      ':author-label="authorLabel(message.actorID, currentUserWithRbac, directoryMembers, { visibility: activeSessionVisibility, optimistic: message.optimistic })"',
    )
  })

  it('wires useWorkspaceDirectory, enrichUserWithDirectory, canShareEntry, and hover card creatorLabel in ThreadsWorkspace', () => {
    expect(threadsWorkspaceSrc).toContain("import { useWorkspaceDirectory } from '@portal/portalkit/workspaceDirectory'")
    expect(threadsWorkspaceSrc).toContain('const directory = useWorkspaceDirectory(() => props.api.ctx)')
    expect(threadsWorkspaceSrc).toContain('enrichUserWithDirectory(props.api.ctx.user ?? null, directoryMembers.value)')
    expect(threadsWorkspaceSrc).toContain('isSessionCreator(entry.session.createdBy, currentUserWithRbac.value)')
    expect(threadsWorkspaceSrc).toContain(
      "authorLabel(\n          entry.session.createdBy,\n          currentUserWithRbac.value,\n          directoryMembers.value,\n          { visibility: entry.session.visibility === 'shared' ? 'shared' : 'private' },",
    )
  })
})
