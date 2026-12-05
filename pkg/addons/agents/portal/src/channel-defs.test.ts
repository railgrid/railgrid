import { describe, expect, it } from 'vitest'
import { CHANNEL_DEFS, SLACK_DEFAULT_SCOPES, channelInbound, connShape, endpoint, isOAuthChannel, isSecretBearingWebhook } from './channel-defs'
import type { Channel } from './types'

const def = (id: string) => CHANNEL_DEFS.find(d => d.id === id)!
const ch = (spec: Channel['spec'], status?: Channel['status']): Channel => ({ metadata: { name: 'c' }, spec, status })

describe('channel forms', () => {
  it('puts a telegram token in the Secret and the chat id in target', () => {
    expect(def('telegram').build({ token: 't', target: '42' }, '')).toEqual({ type: 'telegram', target: '42', secret: { token: 't' } })
  })

  it('builds the three Slack modes', () => {
    const slack = def('slack')
    expect(slack.build({ token: 'xoxb', target: 'C1', signingSecret: 's' }, 'bot')).toEqual({ type: 'slack', target: 'C1', secret: { token: 'xoxb', signing_secret: 's' } })
    expect(slack.build({ target: 'https://hooks.slack.com/services/x' }, 'webhook')).toEqual({ type: 'slack', target: 'https://hooks.slack.com/services/x', secret: {} })
    expect(slack.build({ clientID: 'id', clientSecret: 'sec', scopes: 'chat:write channels:history', target: 'C1' }, 'oauth')).toEqual({
      type: 'slack', target: 'C1', config: { oauthScopes: 'chat:write,channels:history' },
      secret: { client_id: 'id', client_secret: 'sec' }, oauth: true,
    })
    expect(slack.build({ target: 'C1' }, 'oauth').config).toEqual({ oauthScopes: SLACK_DEFAULT_SCOPES })
  })

  it('keeps smtp settings in config and the password in the Secret', () => {
    expect(def('smtp').build({ host: 'h', from: 'a@b', token: 'p', target: 'me@x', port: '' }, '')).toEqual({
      type: 'smtp', target: 'me@x', config: { host: 'h', from: 'a@b' }, secret: { token: 'p' },
    })
  })

  it('tells a discord webhook from a bot', () => {
    expect(def('discord-webhook').build({ target: 'https://discord.com/api/webhooks/1' }, '')).toEqual({ type: 'discord', target: 'https://discord.com/api/webhooks/1', secret: {} })
    expect(connShape(ch({ type: 'discord', target: 'https://discord.com/api/webhooks/1' })).typeLabel).toBe('discord webhook')
    expect(connShape(ch({ type: 'discord', target: '123' })).typeLabel).toBe('discord chat')
  })

  it('never shows a webhook URL', () => {
    const hook = ch({ type: 'slack', target: 'https://hooks.slack.com/services/x' })
    expect(isSecretBearingWebhook(hook)).toBe(true)
    expect(endpoint(hook)).toBe('Configured')
    expect(endpoint(ch({ type: 'telegram', target: '42' }))).toBe('42')
  })

  it('offers inbound only where it can work', () => {
    expect(channelInbound(ch({ type: 'smtp' })).canEnable).toBe(false)
    expect(channelInbound(ch({ type: 'telegram' })).canEnable).toBe(false)
    expect(channelInbound(ch({ type: 'telegram' }, { inboundURL: 'https://x/channels/c/t' })).canEnable).toBe(true)
    expect(channelInbound(ch({ type: 'slack', target: 'https://hooks.slack.com/x' }, { inboundURL: 'u' })).canEnable).toBe(false)
    expect(channelInbound(ch({ type: 'discord', target: '1' }, { inboundURL: 'u' })).canEnable).toBe(false)
    expect(isOAuthChannel(ch({ type: 'slack', config: { oauthScopes: 'chat:write' } }))).toBe(true)
  })
})
