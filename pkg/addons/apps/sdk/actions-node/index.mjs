import { readFile } from 'node:fs/promises';

/**
 * Server-side client for a Railgrid App Studio project's approved integration
 * actions.
 *
 * The SDK calls the apps add-on's `integration-actions` verb, a kcp custom
 * subresource on the Project:
 *
 *   POST <RAILGRID_ACTIONS_BASE_URL>/<alias>
 *   {"input": {"action": "<name>", "actionVersion": "<version>", "input": {...}}}
 *
 * The base URL is injected by the platform and names the tenant cluster and
 * the Project; the SDK only appends an integration alias. The bearer is the
 * Project's short-lived token, which the platform keeps fresh in the file
 * RAILGRID_ACTIONS_TOKEN_FILE names. The SDK must stay server-side because it
 * sends that bearer.
 */

const API_GROUP = 'apps.ai.railgrid.ai';
const API_VERSION = 'v1alpha1';
const API_GROUP_VERSION = `${API_GROUP}/${API_VERSION}`;
const ADDON = 'apps';
const VERB = 'integration-actions';
// The apps add-on's identifier rule for integration aliases, action names and
// action versions (utils/integrations identifierRE).
const IDENTIFIER = /^[A-Za-z_][A-Za-z0-9_-]{0,62}$/;
// The apps add-on echoes X-Request-ID up to this length and replaces a longer one.
const MAX_REQUEST_ID = 160;

export class ActionsClientError extends Error {
  constructor(message, options = {}) {
    super(String(message ?? 'action request failed'));
    this.name = options.name ?? 'ActionsClientError';
    this.code = String(options.code ?? 'action_failed');
    this.status = Number.isInteger(options.status) ? options.status : 0;
    this.requestID = String(options.requestID ?? '');
    this.action = String(options.action ?? '');
    this.actionVersion = String(options.actionVersion ?? '');
    this.failureKind = String(options.failureKind ?? failureKindForCode(this.code));
    this.retryable = options.retryable === true;
    this.body = options.body;
    if (options.cause !== undefined) this.cause = options.cause;
  }
}

/** A failure the apps add-on answered in its envelope's `error`. */
export class ActionError extends ActionsClientError {
  constructor(message, options = {}) {
    super(message, { ...options, name: 'ActionError' });
  }
}

function assertServerOnly() {
  if (typeof window !== 'undefined' || typeof document !== 'undefined') {
    throw new ActionsClientError(
      'The Railgrid Actions SDK is server-only; never expose a caller credential to a browser',
      { code: 'server_only' },
    );
  }
}

function normalizeToken(value) {
  const token = String(value ?? '').trim();
  if (!token) return '';
  return /^Bearer\s+/i.test(token) ? token : `Bearer ${token}`;
}

function isLoopbackHost(hostname) {
  const host = String(hostname ?? '').toLowerCase();
  return host === 'localhost' || host === '127.0.0.1' || host === '::1' || host === '[::1]';
}

function isDNS1123Subdomain(name) {
  const value = String(name ?? '');
  if (value.length === 0 || value.length > 253) return false;
  return value.split('.').every((label) =>
    label.length <= 63 && /^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$/.test(label));
}

function configError(message) {
  return new ActionsClientError(message, { code: 'invalid_config', failureKind: 'configuration' });
}

// validateBaseURL accepts the address the apps add-on derives
// (utils/integrations.BaseURL): the external kcp URL, optionally with a path
// prefix kcp is served under, then
// /clusters/<cluster>/apis/apps.ai.railgrid.ai/v1alpha1/projects/<project>/integration-actions.
function validateBaseURL(raw, allowInsecureLoopback) {
  const value = String(raw ?? '').trim();
  if (!value) throw configError('baseURL is required (RAILGRID_ACTIONS_BASE_URL)');
  let parsed;
  try {
    parsed = new URL(value);
  } catch {
    throw configError('baseURL must be an absolute HTTPS URL');
  }
  if (!parsed.host || parsed.username || parsed.password || parsed.search || parsed.hash || value.includes('\\') || /\/\.\.?(\/|$)/.test(value)) {
    throw configError('baseURL must be an absolute HTTPS URL without credentials, query or fragment');
  }
  const basePath = parsed.pathname.replace(/\/$/, '');
  const segments = basePath.split('/').slice(1);
  const tail = segments.slice(-8);
  if (
    basePath.includes('%')
    || segments.some((segment) => segment === '' || segment === '.' || segment === '..')
    || tail.length !== 8
    || tail[0] !== 'clusters'
    || !/^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$/.test(tail[1])
    || tail[2] !== 'apis'
    || tail[3] !== API_GROUP
    || tail[4] !== API_VERSION
    || tail[5] !== 'projects'
    || !isDNS1123Subdomain(tail[6])
    || tail[7] !== VERB
  ) {
    throw configError(
      `baseURL must be a project's ${VERB} verb: .../clusters/<cluster>/apis/${API_GROUP_VERSION}/projects/<project>/${VERB}`,
    );
  }
  if (parsed.protocol === 'https:') return `${parsed.origin}${basePath}`;
  if (parsed.protocol === 'http:' && allowInsecureLoopback === true && isLoopbackHost(parsed.hostname)) {
    return `${parsed.origin}${basePath}`;
  }
  throw configError('baseURL must use HTTPS (or explicitly allow HTTP loopback for local tests)');
}

function parseAction(action) {
  const value = String(action ?? '').trim();
  const slash = value.indexOf('/');
  if (slash <= 0 || slash !== value.lastIndexOf('/') || slash === value.length - 1) {
    throw new ActionsClientError('action must use the name/version form', {
      code: 'invalid_request', failureKind: 'configuration', action: value,
    });
  }
  const name = value.slice(0, slash);
  const version = value.slice(slash + 1);
  if (!IDENTIFIER.test(name) || !IDENTIFIER.test(version)) {
    throw new ActionsClientError('action name and version must be identifiers', {
      code: 'invalid_request', failureKind: 'configuration', action: value,
    });
  }
  return { name, version };
}

function validateAlias(alias) {
  const name = String(alias ?? '').trim();
  if (!IDENTIFIER.test(name)) {
    throw new ActionsClientError(
      "integration alias must be 1-63 characters of letters, numbers, '_' or '-', starting with a letter or '_'",
      { code: 'invalid_request', failureKind: 'configuration' },
    );
  }
  return name;
}

function tokenFilePath(options) {
  return String(options.tokenFile ?? process.env.RAILGRID_ACTIONS_TOKEN_FILE ?? '').trim();
}

function hasRefreshableCredential(options) {
  if (typeof options.getToken === 'function') return true;
  // A static token takes precedence over the token file, so the file cannot
  // refresh it.
  if (normalizeToken(options.token)) return false;
  return tokenFilePath(options) !== '';
}

async function resolveCredential(options, { forceRefresh = false, signal } = {}) {
  if (typeof options.getToken === 'function') {
    let token;
    try {
      token = await options.getToken({ forceRefresh, signal });
    } catch (error) {
      throw new ActionsClientError('credential provider failed', {
        code: 'credential_provider_failed', retryable: !forceRefresh, cause: error,
      });
    }
    const normalized = normalizeToken(token);
    if (normalized) return normalized;
  } else {
    const normalized = normalizeToken(options.token);
    if (normalized) return normalized;
  }
  const file = tokenFilePath(options);
  if (file) {
    let contents;
    try {
      contents = await readFile(file, 'utf8');
    } catch (error) {
      // The platform mounts the token only while the project has an approved
      // action in force; until then the directory is empty.
      throw new ActionsClientError('the project token file is unavailable; is an action approved?', {
        code: 'credential_file_unavailable', retryable: !forceRefresh, cause: error,
      });
    }
    const normalized = normalizeToken(contents);
    if (normalized) return normalized;
    throw new ActionsClientError('the project token file is empty', {
      code: 'credential_file_unavailable', retryable: !forceRefresh,
    });
  }
  throw new ActionsClientError(
    'a project token is required; pass token, tokenFile or getToken, or set RAILGRID_ACTIONS_TOKEN_FILE',
    { code: 'credential_required' },
  );
}

function timeoutOption(value) {
  if (value === undefined || value === null || value === '') return undefined;
  const number = Number(value);
  if (!Number.isFinite(number) || number < 0) throw configError('timeoutMs must be a non-negative number');
  return number;
}

function composeSignal(parent, timeout) {
  if (timeout === undefined && !parent) return { signal: undefined, cleanup: () => {}, timedOut: () => false };

  const controller = new AbortController();
  let didTimeout = false;
  let timer;
  const abortFromParent = () => controller.abort(parent?.reason);
  if (parent) {
    if (parent.aborted) abortFromParent();
    else parent.addEventListener('abort', abortFromParent, { once: true });
  }
  if (timeout !== undefined) {
    timer = setTimeout(() => {
      didTimeout = true;
      controller.abort(new Error('action request timed out'));
    }, timeout);
  }
  return {
    signal: controller.signal,
    cleanup: () => {
      if (timer !== undefined) clearTimeout(timer);
      if (parent) parent.removeEventListener('abort', abortFromParent);
    },
    timedOut: () => didTimeout,
  };
}

function isAbortError(error) {
  return error?.name === 'AbortError' || error?.code === 'ABORT_ERR';
}

function decodeJSON(text) {
  if (!text) return undefined;
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

function isRecord(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function nonEmptyString(value) {
  return typeof value === 'string' && value.trim() !== '';
}

// envelopeOf is the apps add-on's verb envelope (virtual-workspaces/apps/verbs
// Envelope), or undefined when body is not one:
//
//   {requestID, addon: "apps", verb: "integration-actions",
//    resourceRef: {apiVersion, kind, resource: "projects", name},
//    result | error: {code, message, retryable}}
function envelopeOf(body) {
  if (!isRecord(body)) return undefined;
  const ref = body.resourceRef;
  if (
    !nonEmptyString(body.requestID) || body.addon !== ADDON || body.verb !== VERB
    || !isRecord(ref) || ref.apiVersion !== API_GROUP_VERSION || ref.resource !== 'projects'
    || !nonEmptyString(ref.kind) || !nonEmptyString(ref.name)
  ) {
    return undefined;
  }
  const hasResult = Object.prototype.hasOwnProperty.call(body, 'result');
  const hasError = body.error !== undefined && body.error !== null;
  if (hasResult === hasError) return undefined;
  const envelope = {
    requestID: body.requestID,
    addon: body.addon,
    verb: body.verb,
    resourceRef: { apiVersion: ref.apiVersion, kind: ref.kind, resource: ref.resource, name: ref.name },
  };
  if (hasError) {
    const error = body.error;
    if (!isRecord(error) || !nonEmptyString(error.code) || !nonEmptyString(error.message) || typeof error.retryable !== 'boolean') {
      return undefined;
    }
    envelope.error = { code: error.code, message: error.message, retryable: error.retryable };
    if (isRecord(error.details)) envelope.error.details = error.details;
  } else {
    envelope.result = body.result;
  }
  return envelope;
}

// looksLikeEnvelope says the apps add-on answered, even if malformed: such a
// 401 is the add-on's, not kcp's, and refreshing the token cannot help.
function looksLikeEnvelope(body) {
  return isRecord(body) && ['addon', 'verb', 'resourceRef'].some((key) =>
    Object.prototype.hasOwnProperty.call(body, key));
}

function failureKindForCode(code) {
  if (['invalid_config', 'invalid_request', 'server_only'].includes(code)) return 'configuration';
  if (String(code).startsWith('credential_')) return 'credentials';
  if (['network_error', 'timeout', 'aborted'].includes(code)) return 'network';
  if (code === 'invalid_response') return 'upstream';
  return 'request';
}

function failureKindForStatus(status) {
  if (status === 401) return 'authentication';
  if (status === 403) return 'authorization';
  if (status === 404) return 'route';
  if (status === 409) return 'contract';
  if (status >= 500) return 'upstream';
  return 'request';
}

// httpError is an answer that is not the add-on's envelope: kcp's front door
// refusing the request (a Kubernetes Status), or something in between.
function httpError(status, body, action) {
  const message = isRecord(body) ? String(body.message ?? '') : '';
  const failureKind = failureKindForStatus(status);
  const code = {
    authentication: 'authentication_failed',
    authorization: 'authorization_failed',
    route: 'route_not_found',
    contract: 'conflict',
    upstream: 'upstream_failed',
    request: 'http_error',
  }[failureKind];
  return new ActionsClientError(message || `action request failed with HTTP ${status}`, {
    code, status, body, retryable: status >= 500, failureKind,
    action: `${action.name}/${action.version}`, actionVersion: action.version,
  });
}

export class ActionsClient {
  constructor(options = {}) {
    assertServerOnly();
    this.baseURL = validateBaseURL(
      options.baseURL ?? process.env.RAILGRID_ACTIONS_BASE_URL,
      options.allowInsecureLoopback === true,
    );
    this.fetch = options.fetch ?? globalThis.fetch;
    if (typeof this.fetch !== 'function') throw configError('fetch is required');
    if (options.token !== undefined && typeof options.token !== 'string') throw configError('token must be a string');
    if (options.getToken !== undefined && typeof options.getToken !== 'function') throw configError('getToken must be a function');
    this.options = { ...options, baseURL: this.baseURL };
  }

  integration(alias) {
    const name = validateAlias(alias);
    return {
      invoke: (action, input, requestOptions) => this.invoke(name, action, input, requestOptions),
      invokeEnvelope: (action, input, requestOptions) => this.invokeEnvelope(name, action, input, requestOptions),
    };
  }

  async invoke(alias, action, input = {}, requestOptions = {}) {
    const envelope = await this.invokeEnvelope(alias, action, input, requestOptions);
    return envelope.result;
  }

  async invokeEnvelope(alias, action, input = {}, requestOptions = {}) {
    assertServerOnly();
    const integration = validateAlias(alias);
    const parsed = parseAction(action);
    if (input === undefined || input === null) input = {};
    if (typeof input !== 'object') {
      throw new ActionsClientError('action input must be an object or an array', { code: 'invalid_request' });
    }
    const sendAs = requestOptions.sendAs ?? 'input';
    if (sendAs !== 'input' && sendAs !== 'body') throw configError("sendAs must be 'input' or 'body'");

    const options = { ...this.options, ...requestOptions };
    const headers = { Accept: 'application/json', 'Content-Type': 'application/json' };
    if (options.requestID !== undefined) {
      const requestID = String(options.requestID).trim();
      if (!requestID || requestID.length > MAX_REQUEST_ID || /[\u0000-\u001f\u007f]/.test(requestID)) {
        throw configError(`requestID must be 1-${MAX_REQUEST_ID} printable characters`);
      }
      headers['X-Request-ID'] = requestID;
    }
    const request = { action: parsed.name, actionVersion: parsed.version };
    request[sendAs] = input;
    const payload = JSON.stringify({ input: request });
    const url = `${this.baseURL}/${encodeURIComponent(integration)}`;
    const failure = { action: `${parsed.name}/${parsed.version}`, actionVersion: parsed.version };

    const { signal, cleanup, timedOut } = composeSignal(options.signal, timeoutOption(options.timeoutMs));
    try {
      for (let attempt = 0; attempt < 2; attempt += 1) {
        const token = await resolveCredential(options, { forceRefresh: attempt > 0, signal });
        let response;
        let body;
        try {
          response = await this.fetch(url, {
            method: 'POST',
            headers: { ...headers, Authorization: token },
            body: payload,
            signal,
            redirect: 'error',
          });
          body = decodeJSON(await response.text());
        } catch (error) {
          if (timedOut()) {
            throw new ActionsClientError('action request timed out', { ...failure, code: 'timeout', retryable: true, cause: error });
          }
          if (isAbortError(error) || signal?.aborted) {
            throw new ActionsClientError('action request was aborted', { ...failure, code: 'aborted', retryable: true, cause: error });
          }
          throw new ActionsClientError('action request failed', { ...failure, code: 'network_error', retryable: true, cause: error });
        }

        const envelope = envelopeOf(body);
        if (!envelope) {
          // kcp refused the bearer before the add-on saw the request: read the
          // token again once, it may have been replaced.
          if (response.status === 401 && attempt === 0 && !looksLikeEnvelope(body) && hasRefreshableCredential(options)) continue;
          if (!response.ok) throw httpError(response.status, body, parsed);
          throw new ActionsClientError('the answer is not the apps add-on\'s envelope', {
            ...failure, code: 'invalid_response', status: response.status, body,
          });
        }
        if (envelope.error) {
          throw new ActionError(envelope.error.message, {
            ...failure,
            code: envelope.error.code,
            status: response.status,
            requestID: envelope.requestID,
            retryable: envelope.error.retryable,
            failureKind: failureKindForStatus(response.status),
            body,
          });
        }
        if (!response.ok) throw httpError(response.status, body, parsed);
        return envelope;
      }
      throw new ActionsClientError('authentication failed', { ...failure, code: 'authentication_failed', status: 401, failureKind: 'authentication' });
    } finally {
      cleanup();
    }
  }
}

export function createActionsClient(options) {
  return new ActionsClient(options);
}

export default createActionsClient;
