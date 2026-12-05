// The channel half of v1's conn-defs.ts: what a Channel of each type asks
// for, each field labelled with where to get the value. The tool, MCP,
// search and HTTP connection types are the ai add-on's ToolConnections now
// and are managed on its pages.
//
// A v2 Channel (agents.ai.railgrid.ai) is spec.type, spec.target (where
// messages go), spec.config (what else is not secret) and spec.secretRef, a
// Secret in namespace default holding "token" (the bot token or SMTP
// password) and, for Slack, "signing_secret"; for Slack OAuth also
// "client_id" and "client_secret" (pkg/addons/agents/channels).

import type { Channel } from './types'

export interface ConnField {
  key: string
  label: string
  hint?: string
  placeholder?: string
  password?: boolean
  required?: boolean
}

export interface ConnMode {
  id: string
  label: string
  fields: ConnField[]
  advanced?: ConnField[]
}

// ChannelWrite is what a form builds: the Channel's spec fields and the
// values that go into its Secret.
export interface ChannelWrite {
  type: string
  target?: string
  config?: Record<string, string>
  // secret is the Secret's keys; empty values are left out.
  secret: Record<string, string>
  // oauth: connect with the authorize verb once created.
  oauth?: boolean
}

export interface ConnTypeDef {
  id: string
  label: string
  desc: string
  setup?: string[]
  fields?: ConnField[]
  modes?: ConnMode[]
  advanced?: ConnField[]
  build: (v: Record<string, string>, mode: string) => ChannelWrite
}

// Slack signs every Events API request with the app's signing secret; the
// add-on refuses inbound events it cannot verify, so a Slack channel that
// should receive chat needs it.
export const SLACK_SIGNING_SECRET_FIELD: ConnField = {
  key: 'signingSecret',
  label: 'Signing secret',
  password: true,
  hint: 'Slack app → Basic Information → App Credentials → Signing Secret. Required for inbound chat (Events API); the add-on verifies every request with it.',
}

// channels/oauth DefaultSlackScopes.
export const SLACK_DEFAULT_SCOPES = 'chat:write,channels:history,groups:history,im:history'

function compact(values: Record<string, string | undefined>): Record<string, string> {
  const out: Record<string, string> = {}
  for (const [k, v] of Object.entries(values)) if (v) out[k] = v
  return out
}

export const CHANNEL_DEFS: ConnTypeDef[] = [
  {
    id: 'telegram',
    label: 'Telegram',
    desc: 'Notify + chat with your agent on Telegram',
    fields: [
      { key: 'token', label: 'Bot token', password: true, required: true, hint: 'Create a bot with @BotFather — it gives a token like 12345:ABC…' },
      { key: 'target', label: 'Chat ID', required: true, hint: 'Your numeric chat id — message @userinfobot to get it (or a group id).' },
    ],
    build: v => ({ type: 'telegram', target: v.target, secret: compact({ token: v.token }) }),
  },
  {
    id: 'slack',
    label: 'Slack',
    desc: 'Notify + chat in Slack',
    modes: [
      {
        id: 'bot',
        label: 'Bot token',
        fields: [
          { key: 'token', label: 'Bot token', password: true, required: true, hint: 'xoxb-… from your Slack app → OAuth & Permissions. Needs chat:write.' },
          { key: 'target', label: 'Channel ID', required: true, hint: 'e.g. C0123ABC — channel → View details → bottom.' },
          SLACK_SIGNING_SECRET_FIELD,
        ],
      },
      {
        id: 'webhook',
        label: 'Incoming webhook',
        fields: [{ key: 'target', label: 'Webhook URL', required: true, hint: 'https://hooks.slack.com/services/… — outbound notify only, no inbound chat.' }],
      },
      {
        id: 'oauth',
        label: 'OAuth app',
        fields: [
          { key: 'clientID', label: 'Client ID', hint: 'From your Slack app → Basic Information. Leave empty to use the operator’s Slack app, when the add-on has one.' },
          { key: 'clientSecret', label: 'Client secret', password: true },
          { key: 'scopes', label: 'Scopes', placeholder: 'chat:write,channels:history', hint: 'Comma-separated. Empty asks for chat:write and the history scopes inbound chat reads.' },
          { key: 'target', label: 'Channel ID', required: true },
          SLACK_SIGNING_SECRET_FIELD,
        ],
      },
    ],
    build: (v, mode) => {
      if (mode === 'webhook') return { type: 'slack', target: v.target, secret: {} }
      if (mode === 'oauth') {
        return {
          type: 'slack',
          target: v.target,
          // Written even when left empty (the add-on's default): the key is
          // also what marks the channel as an OAuth one (isOAuthChannel).
          config: { oauthScopes: v.scopes?.split(/[\s,]+/).filter(Boolean).join(',') || SLACK_DEFAULT_SCOPES },
          secret: compact({ client_id: v.clientID, client_secret: v.clientSecret, signing_secret: v.signingSecret }),
          oauth: true,
        }
      }
      return { type: 'slack', target: v.target, secret: compact({ token: v.token, signing_secret: v.signingSecret }) }
    },
  },
  {
    id: 'discord',
    label: 'Discord chat',
    desc: 'Two-way chat with your agent (bot)',
    setup: [
      'Create the bot: <a href="https://discord.com/developers/applications" target="_blank" rel="noopener">Discord Developer Portal</a> → <strong>New Application</strong> → <strong>Bot</strong> → <strong>Reset Token</strong> → copy it into <strong>Bot token</strong> below.',
      'Enable reading messages: on that same <strong>Bot</strong> page, turn ON <strong>MESSAGE CONTENT INTENT</strong> (privileged). Without it the bot can’t see what you type.',
      'Invite it to your server: <strong>OAuth2 → URL Generator</strong> → scope <code>bot</code> → permissions <strong>View Channel</strong>, <strong>Send Messages</strong>, <strong>Read Message History</strong> → open the generated URL and add the bot. (Missing these → 403 on send.)',
      '(Optional) Home channel: enable <strong>Developer Mode</strong> (User Settings → Advanced), right-click a text channel → <strong>Copy ID</strong> → paste below. Needed if you want notify/scheduled output delivered to Discord.',
      'Chat: <strong>DM the bot</strong> or <strong>@-mention</strong> it in any channel it can see. With a home channel set, it also replies there without a mention.',
    ],
    fields: [
      { key: 'token', label: 'Bot token', password: true, required: true, hint: 'From the Bot page → Reset Token (step 1).' },
      { key: 'target', label: 'Home channel ID', hint: 'Right-click a channel → Copy ID. The bot auto-replies here (no @-mention) and scheduled/notify output is delivered here. Blank still works for chat — it replies to DMs and @-mentions in any channel — but leave it set if you want this agent to notify you.' },
    ],
    build: v => ({ type: 'discord', target: v.target || undefined, secret: compact({ token: v.token }) }),
  },
  {
    id: 'discord-webhook',
    label: 'Discord webhook',
    desc: 'Notify a Discord channel (outbound only)',
    fields: [
      { key: 'target', label: 'Webhook URL', required: true, hint: 'Channel → Edit Channel → Integrations → Webhooks → New Webhook → Copy URL. Outbound only, no chat.' },
    ],
    build: v => ({ type: 'discord', target: v.target, secret: {} }),
  },
  {
    id: 'smtp',
    label: 'Email (SMTP)',
    desc: 'Send email notifications',
    fields: [
      { key: 'host', label: 'SMTP host', required: true, placeholder: 'smtp.gmail.com' },
      { key: 'port', label: 'Port', placeholder: '587' },
      { key: 'from', label: 'From address', required: true, placeholder: 'agent@example.com' },
      { key: 'username', label: 'Username', placeholder: '(defaults to the From address)' },
      { key: 'token', label: 'Password', password: true, required: true, hint: 'SMTP password or an app password.' },
      { key: 'target', label: 'Send to', required: true, placeholder: 'you@example.com' },
    ],
    advanced: [{ key: 'subject', label: 'Subject', placeholder: 'Message from your agent' }],
    build: v => ({
      type: 'smtp',
      target: v.target,
      config: compact({ host: v.host, port: v.port, from: v.from, username: v.username, subject: v.subject }),
      secret: compact({ token: v.token }),
    }),
  },
]

// Discord is ONE type with two shapes: a webhook (target is an https:// URL,
// no secret — outbound only) or a chat bot (target is a numeric id or blank,
// secret is the bot token). Derived here once for every place that renders
// or edits a Discord channel.
export interface ConnShape {
  discordWebhook: boolean
  discordBot: boolean
  typeLabel: string
}

export function connShape(c: Pick<Channel, 'spec'>): ConnShape {
  const isDiscord = c.spec.type === 'discord'
  const discordWebhook = isDiscord && (c.spec.target || '').startsWith('https://')
  const discordBot = isDiscord && !discordWebhook
  return {
    discordWebhook,
    discordBot,
    typeLabel: discordWebhook ? 'discord webhook' : discordBot ? 'discord chat' : c.spec.type,
  }
}

/** Webhook URLs are credentials: show their configured state, never the value. */
export function isSecretBearingWebhook(c: Pick<Channel, 'spec'>): boolean {
  const target = (c.spec.target || '').trim().toLowerCase()
  return (c.spec.type === 'slack' && target.startsWith('https://hooks.slack.com/')) || connShape(c).discordWebhook
}

/** A Slack channel connected with OAuth: its token is written by the sign-in. */
export function isOAuthChannel(c: Pick<Channel, 'spec'>): boolean {
  return c.spec.type === 'slack' && !!c.spec.config?.oauthScopes
}

// The commands a person may write on a channel an agent talks on: answered
// in the chat at once, with no model (README, Talking on a Channel).
export const CHAT_COMMANDS: { command: string; description: string }[] = [
  { command: '/help', description: 'The commands.' },
  { command: '/inbox', description: 'The agent’s pending approvals and questions, newest first, numbered.' },
  { command: '/approve [N]', description: 'Approve the only pending request, or number N; its turn resumes.' },
  { command: '/deny [N]', description: 'Deny the only pending request, or number N.' },
  { command: '/answer [N] <text>', description: 'Answer a question; its turn resumes.' },
  { command: '/cancel [N]', description: 'Stop one of the agent’s active runs.' },
  { command: '/status', description: 'The agent’s model and how many requests wait.' },
  { command: '/new', description: 'The next message starts a fresh session.' },
]

// channelReceives: people can write to the agent on this channel.
export function channelReceives(c: Pick<Channel, 'spec'>): boolean {
  return c.spec.type === 'telegram' || (c.spec.type === 'slack' && !isSecretBearingWebhook(c)) || connShape(c).discordBot
}

export interface InboundState {
  // canEnable: the type takes inbound and enable-inbound has something to do.
  canEnable: boolean
  note: string
}

// channelInbound says whether a Channel can receive messages for an agent.
// Chat-capable: telegram and slack (webhook inbound, registered with
// enable-inbound) and the Discord bot; send-only otherwise.
export function channelInbound(c: Pick<Channel, 'spec' | 'status'>): InboundState {
  const shape = connShape(c)
  if (!channelReceives(c)) return { canEnable: false, note: 'Send-only — this channel can notify you, but can’t receive chat.' }
  if (shape.discordBot) return { canEnable: false, note: 'Inbound is automatic — the Discord bot delivers messages while linked.' }
  if (!c.status?.inboundURL) return { canEnable: false, note: 'No inbound address yet — the add-on needs a public address (AGENTS_PUBLIC_URL) to receive chat.' }
  return {
    canEnable: true,
    note: c.spec.type === 'slack'
      ? 'Enable inbound to get the Request URL to paste into the Slack app’s Event Subscriptions.'
      : 'Enable inbound to register the webhook with Telegram.',
  }
}

// endpoint is what the collection shows for a channel's destination.
export function endpoint(c: Pick<Channel, 'spec'>): string {
  if (isSecretBearingWebhook(c)) return 'Configured'
  return c.spec.target || ''
}

export function endpointLabel(c: Pick<Channel, 'spec'>): string {
  const shape = connShape(c)
  if (shape.discordWebhook) return 'Webhook URL'
  if (shape.discordBot) return 'Channel ID (optional)'
  if (c.spec.type === 'slack') return 'Webhook URL / channel'
  if (c.spec.type === 'smtp') return 'Send to'
  return 'Channel / chat ID'
}
