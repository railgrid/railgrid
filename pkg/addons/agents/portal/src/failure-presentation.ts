export type RunFailurePhase = 'failed' | 'aborted' | 'interrupted'
export type FailureRecoveryTarget = 'agent-config' | 'model-connections'

/**
 * When a failure says the provider takes the request again. The backend closes
 * a provider's failure with "; retry after <RFC 3339, UTC>"; this is that time
 * and how to introduce it.
 */
export interface RunFailureRetry {
  /** The earliest complete time the message names, RFC 3339. */
  time: string
  /**
   * What the line says before the time: nothing when the title already says
   * the allowance is spent, that it is spent, or only that the provider asked
   * to wait.
   */
  lead: 'none' | 'allowance' | 'provider'
  /** Several models were tried and they name different times. */
  several: boolean
}

export interface RunFailurePresentation {
  title: string
  summary: string
  retry?: RunFailureRetry
  recovery?: {
    label: string
    target: FailureRecoveryTarget
  }
}

const MAX_DIAGNOSTIC_LENGTH = 4_000
const HARNESS_START_404_PREFIX = 'starting the harness turn: runner HTTP 404:'
const HARNESS_START_SERVER_ERROR = /^starting the harness turn: runner HTTP 5[0-9]{2}:/
const EDGE_SERVICE_GROUP = 'edges.railgrid.ai'

const RETRY_AFTER = /; retry after (\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z)/g
// A Run keeps 2048 bytes of a failure, so the last phrase may be cut anywhere
// in its time. That one is not a time to show, and not words to quote either.
const CLIPPED_RETRY_AFTER = /; retry after [\dT:-]*(?:…|\.{3})?\s*$/

/**
 * retryAfterTimes is every complete retry time a failure names, earliest
 * first, each once. One closes each model's failure when fallbacks were tried.
 */
export function retryAfterTimes(diagnostic: string): string[] {
  const times = new Map<number, string>()
  for (const match of diagnostic.matchAll(RETRY_AFTER)) {
    const ms = Date.parse(match[1])
    if (Number.isFinite(ms) && !times.has(ms)) times.set(ms, match[1])
  }
  return [...times.entries()].sort((a, b) => a[0] - b[0]).map(entry => entry[1])
}

/** stripRetryAfter is the failure's own words, without the retry phrases. */
export function stripRetryAfter(diagnostic: string): string {
  return diagnostic.replace(RETRY_AFTER, '').replace(CLIPPED_RETRY_AFTER, '')
}

/** formatWait is a span in at most two units: "3h 12m", "2d 4h", "40m". */
export function formatWait(ms: number): string {
  const minutes = Math.floor(ms / 60_000)
  if (minutes < 1) return 'less than a minute'
  const days = Math.floor(minutes / 1440)
  const hours = Math.floor((minutes % 1440) / 60)
  const rest = minutes % 60
  if (days > 0) return hours ? `${days}d ${hours}h` : `${days}d`
  if (hours > 0) return rest ? `${hours}h ${rest}m` : `${hours}h`
  return `${rest}m`
}

function clockTime(ms: number, nowMs: number, options: { locale?: string; timeZone?: string }): string {
  const zone = options.timeZone ? { timeZone: options.timeZone } : {}
  const format = (value: number, parts: Intl.DateTimeFormatOptions) =>
    new Intl.DateTimeFormat(options.locale, { ...parts, ...zone }).format(new Date(value))
  const day: Intl.DateTimeFormatOptions = { year: 'numeric', month: 'numeric', day: 'numeric' }
  const time: Intl.DateTimeFormatOptions = { hour: '2-digit', minute: '2-digit' }
  try {
    // The day is named only when it is not today.
    return format(ms, day) === format(nowMs, day) ? format(ms, time) : format(ms, { month: 'short', day: 'numeric', ...time })
  } catch {
    return new Date(ms).toISOString().slice(11, 16) + ' UTC'
  }
}

/**
 * retryAfterLine is the plain sentence for a failure's retry time at nowMs:
 * the local clock time and how long that is from now. A time that has passed
 * is "now", never a negative wait. Locale and time zone are the browser's
 * unless given.
 */
export function retryAfterLine(retry: RunFailureRetry, nowMs: number, options: { locale?: string; timeZone?: string } = {}): string {
  const ms = Date.parse(retry.time)
  if (!Number.isFinite(ms)) return ''
  if (ms <= nowMs) {
    const again = 'It should be available again now.'
    return retry.lead === 'allowance' ? `The model’s allowance was spent. ${again}` : again
  }
  const when = `${clockTime(ms, nowMs, options)} (in ${formatWait(ms - nowMs)})`
  if (retry.lead === 'provider') return `The provider asked to retry after ${when}.`
  const back = retry.several ? `The first model is back at ${when}.` : `It is back at ${when}.`
  if (retry.lead === 'none') return back
  return `${retry.several ? 'The models’ allowances are spent.' : 'The model’s allowance is spent.'} ${back}`
}

function record(value: unknown): Record<string, unknown> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined
  return value as Record<string, unknown>
}

function missingRunnerService(diagnostic: string): string | undefined {
  if (!diagnostic.startsWith(HARNESS_START_404_PREFIX)) return undefined

  let status: Record<string, unknown> | undefined
  try {
    status = record(JSON.parse(diagnostic.slice(HARNESS_START_404_PREFIX.length).trim()))
  } catch {
    return undefined
  }

  if (
    !status ||
    status.kind !== 'Status' ||
    status.apiVersion !== 'v1' ||
    status.status !== 'Failure' ||
    status.reason !== 'NotFound' ||
    status.code !== 404
  ) return undefined

  const details = record(status.details)
  const name = details?.name
  if (
    details?.group !== EDGE_SERVICE_GROUP ||
    details.kind !== 'services' ||
    typeof name !== 'string' ||
    name.length > 63 ||
    !/^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$/.test(name) ||
    status.message !== `services.${EDGE_SERVICE_GROUP} "${name}" not found`
  ) return undefined

  return name
}

/** Redact common credential forms without truncating the surrounding text. */
export function redactTechnicalSecrets(value: string): string {
  return value
    .replace(/(\b(?:proxy-)?authorization\s*:\s*)(?:bearer|basic)\s+[^\s,;"']+/gi, '$1[redacted]')
    .replace(/(\b(?:bearer|basic)\s+)[A-Za-z0-9._~+\/-]{8,}={0,2}/gi, '$1[redacted]')
    // Consume escaped quotes with their value, including Python-style quoted
    // fields. Otherwise a quote inside a secret can expose the remaining bytes.
    .replace(/(["']?(?:api[_-]?key|token|access[_-]?token|refresh[_-]?token|password|passwd|secret|client[_-]?secret|credential)["']?\s*[:=]\s*)(?:"(?:\\[\s\S]|[^"\\])*(?:"|$)|'(?:\\[\s\S]|[^'\\])*(?:'|$)|[^\s,;&}]+)/gi, '$1[redacted]')
    .replace(/(^|\s)(--(?:api[_-]?key|(?:access[_-]?|refresh[_-]?)?token|password|passwd|secret|client[_-]?secret|credential)[ \t]+)(?:"(?:\\[\s\S]|[^"\\])*(?:"|$)|'(?:\\[\s\S]|[^'\\])*(?:'|$)|[^\s;&|]+)/gi, '$1$2[redacted]')
    .replace(/(https?:\/\/)[^/\s:@]+:[^@\s/]+@/gi, '$1[redacted]@')
    .replace(/\b(?:sk-(?:proj|live|test|ant-[a-z0-9]+)-|sk-)[A-Za-z0-9_-]{16,}\b/gi, '[redacted key]')
    .replace(/\b(?:gh[pousr]_|xox[baprs]-)[A-Za-z0-9-]{16,}\b/gi, '[redacted token]')
    .replace(/\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b/g, '[redacted token]')
}

export function sanitizeTechnicalDiagnostic(value: string | null | undefined): string {
  if (!value || !value.trim()) return ''
  let safe = redactTechnicalSecrets(value)
  if (Array.from(safe).length > MAX_DIAGNOSTIC_LENGTH) {
    safe = `${Array.from(safe).slice(0, MAX_DIAGNOSTIC_LENGTH).join('').trimEnd()}… (truncated)`
  }
  return safe
}

/** Redact before shortening so a preview never exposes a partial credential. */
export function technicalDiagnosticExcerpt(value: string | null | undefined, limit: number): { text: string; truncated: boolean } {
  const safe = sanitizeTechnicalDiagnostic(value)
  const chars = Array.from(safe)
  const truncated = chars.length > limit
  return { text: truncated ? `${chars.slice(0, limit).join('')}…` : safe, truncated }
}

export function runFailurePresentation(phase: RunFailurePhase, diagnostic: string): RunFailurePresentation {
  if (phase === 'aborted') {
    if (/deadline|time[ -]?out|timed out/i.test(diagnostic)) {
      return {
        title: 'Run timed out',
        summary: 'The run reached its configured time limit. Review the agent settings before starting another run; any partial output and completed steps remain below.',
        recovery: { label: 'Review agent settings', target: 'agent-config' },
      }
    }
    return {
      title: 'Run canceled',
      summary: 'The run ended before it finished. Any partial output and completed steps remain available below.',
    }
  }

  if (phase === 'interrupted') {
    return {
      title: 'Chat connection interrupted',
      summary: 'A chat stream error does not confirm whether the run completed. Check its latest state before deciding whether to try again.',
    }
  }

  // A failed Start request can have an unknown outcome: the runner may have
  // accepted it before the response was lost. Check the durable run before
  // offering another attempt.
  if (
    HARNESS_START_SERVER_ERROR.test(diagnostic) ||
    diagnostic.startsWith('confirming runner dispatch:') ||
    diagnostic.startsWith('confirming the runner outcome:')
  ) {
    return {
      title: 'Outcome unknown',
      summary: 'Check the run’s latest status and any changes it made before retrying.',
    }
  }

  if (diagnostic.startsWith('connecting to the runner before dispatch:')) {
    return {
      title: 'Connection failed',
      summary: 'The run could not reach the runner before dispatch. Check the runner connection before retrying.',
    }
  }

  const missingService = missingRunnerService(diagnostic)
  if (missingService) {
    return {
      title: 'Connection failed',
      summary: `Runner “${missingService}” wasn’t found.`,
      recovery: { label: 'Review agent settings', target: 'agent-config' },
    }
  }

  if (/runner execution capacity is full|attempt is still executing \(busy\)/i.test(diagnostic)) {
    return {
      title: 'Harness is busy',
      summary: 'Another turn or pending approval is currently using this harness. Finish, approve, or stop it in its thread, then try again.',
    }
  }

  // A model provider refuses with HTTP 402 (or says so in words) when the
  // account behind the model connection is out of credits or over its spend
  // limit. Retrying does not help until someone adds credits or switches model.
  // A rate limit or a quota setting is not this: those keep the generic
  // failure, which quotes the error.
  const outOfCredits = /\bHTTP 402\b|\b402\b.{0,40}(?:payment|credit)|(?:insufficient|out of|no)\s+(?:[\w-]+\s+){0,3}(?:credits?|balance)\b|\bcredit balance\b.{0,20}\btoo low\b|insufficient_quota|payment required/i.test(diagnostic)
  // A failure that says when to retry closes each model's words with the
  // time. The time is shown as its own line (retryAfterLine); the phrase stays
  // in the technical details and out of the sentence a person reads. With
  // fallbacks there is one time per model and the run goes on as soon as any
  // model answers, so the earliest is the one to wait for.
  const times = retryAfterTimes(diagnostic)
  const retryAt = (lead: RunFailureRetry['lead']): { retry?: RunFailureRetry } =>
    times.length ? { retry: { time: times[0], lead, several: times.length > 1 } } : {}
  const allowance = outOfCredits || /\b429\b|rate[ _-]?limit|too many requests|quota|allowance|resource_exhausted/i.test(diagnostic)
  const waitLead: RunFailureRetry['lead'] = allowance ? 'allowance' : 'provider'

  // Credits do not come back by themselves; an allowance with a time does.
  if (outOfCredits && times.length) {
    return {
      title: 'The model’s allowance is spent',
      summary: 'The model provider refused this run because the allowance behind the model connection is spent. Retry from where it failed once it is back, or choose another model.',
      recovery: { label: 'Review model connections', target: 'model-connections' },
      ...retryAt('none'),
    }
  }
  if (outOfCredits) {
    return {
      title: 'The model is out of credits',
      summary: 'The model provider refused this run because the account behind the model connection has no credits left for it. Add credits to that account or choose another model, then retry from where it failed.',
      recovery: { label: 'Review model connections', target: 'model-connections' },
    }
  }

  const unsupportedReasoning = /reasoning[ _-]?(?:effort|setting|parameter|level)/i.test(diagnostic)
    && /unsupported|not supported|does not support|invalid/i.test(diagnostic)
  if (unsupportedReasoning) {
    return {
      title: 'The model rejected a reasoning setting',
      summary: 'This model does not accept a reasoning setting sent with the run. Choose a compatible model or share the technical details with a workspace administrator.',
      recovery: { label: 'Review model selection', target: 'agent-config' },
      ...retryAt(waitLead),
    }
  }

  // Tools can fail with the same status/key words as a model. Only name a
  // model-specific recovery when the diagnostic identifies that source.
  const modelSource = /\b(?:model provider|model connection|language model|llm|chat completion|openai|anthropic)\b/i.test(diagnostic)
  const credentialFailure = modelSource && /(?:invalid|missing|expired|rejected|unauthorized|authentication failed).{0,50}(?:api[ _-]?key|credential|model provider|connection)|(?:api[ _-]?key|credential|model provider|connection).{0,50}(?:invalid|missing|expired|rejected|unauthorized|authentication failed)/i.test(diagnostic)
  if (credentialFailure) {
    return {
      title: 'The model connection could not authenticate',
      summary: 'The provider did not accept the configured access. Review the model connection before starting another run.',
      recovery: { label: 'Review model connections', target: 'model-connections' },
      ...retryAt(waitLead),
    }
  }

  const badRequest = modelSource && /\b400\s*(?:bad request)?\b|\binvalid request\b/i.test(diagnostic)
  if (badRequest) {
    return {
      title: 'The model rejected this request',
      summary: 'Review the agent’s model and request settings, then inspect the technical details before starting another run.',
      recovery: { label: 'Review agent settings', target: 'agent-config' },
      ...retryAt(waitLead),
    }
  }

  // Say what failed: a reader should not have to find the error in the
  // run's details to learn the cause.
  const reason = technicalDiagnosticExcerpt(stripRetryAfter(diagnostic.split('\n')[0] ?? '').trim(), 240).text
  return {
    title: 'Run failed',
    summary: reason ? `The run stopped with: ${reason}` : 'Review the run details for more information.',
    ...retryAt(waitLead),
  }
}

export function inboxResolutionFailureMessage(decision: 'approve' | 'deny' | 'answer', status?: number): string {
  const kind = decision === 'answer' ? 'question' : 'approval'
  if (status === 403) {
    const action = kind === 'question' ? 'answer this question' : 'resolve this approval'
    return `You do not have permission to ${action}. Ask a workspace administrator to review your access.`
  }
  if (status === 404) {
    return `This ${kind} is no longer available. The current run status is refreshing.`
  }
  if (kind === 'question') {
    return 'Could not confirm your answer. The current run status is refreshing to check whether a reply is still needed.'
  }
  return 'Could not confirm the decision. The current run status is refreshing to check whether approval is still needed.'
}
