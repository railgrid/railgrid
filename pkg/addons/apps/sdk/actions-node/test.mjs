import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import {
  ActionError,
  ActionsClientError,
  createActionsClient,
} from './index.mjs';

// What the apps add-on hands the app (utils/integrations.BaseURL).
const actionsBaseURL = 'https://kcp.example/clusters/1qi2ip8m609hl73p/apis/apps.ai.railgrid.ai/v1alpha1/projects/demo/integration-actions';
const projectRef = { apiVersion: 'apps.ai.railgrid.ai/v1alpha1', kind: 'Project', resource: 'projects', name: 'demo' };

// envelope is the apps add-on's verb envelope (virtual-workspaces/apps/verbs).
function envelope(fields = { result: { rows: [{ id: 1 }] } }, requestID = 'request-1') {
  return { requestID, addon: 'apps', verb: 'integration-actions', resourceRef: projectRef, ...fields };
}

function respond(body, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

// decodeAsServer reads a body as the apps add-on does: verbs.DecodeInput
// (exactly {"input": ...}, unknown fields refused) into
// integrations.InvokeRequest {action, actionVersion, version, input, body}.
function decodeAsServer(raw) {
  const outer = JSON.parse(raw);
  assert.deepEqual(Object.keys(outer), ['input'], 'the body must be {"input": ...}');
  const request = outer.input;
  for (const key of Object.keys(request)) {
    assert.ok(['action', 'actionVersion', 'version', 'input', 'body'].includes(key), `InvokeRequest has no field ${key}`);
  }
  return request;
}

test('posts the v2 invoke request to <base>/<alias> and unwraps the result', async () => {
  let request;
  const client = createActionsClient({
    baseURL: `${actionsBaseURL}/`,
    token: 'project-token',
    fetch: async (url, options) => {
      request = { url, options };
      return respond(envelope());
    },
  });

  const result = await client.integration('sales').invoke('query_table/v1', { limit: 1 });

  assert.deepEqual(result, { rows: [{ id: 1 }] });
  assert.equal(request.url, `${actionsBaseURL}/sales`);
  assert.equal(request.options.method, 'POST');
  assert.equal(request.options.headers.Authorization, 'Bearer project-token');
  assert.equal(request.options.redirect, 'error');
  assert.deepEqual(decodeAsServer(request.options.body), {
    action: 'query_table', actionVersion: 'v1', input: { limit: 1 },
  });
});

test('sends the payload as the whole body when asked', async () => {
  let body;
  const client = createActionsClient({
    baseURL: actionsBaseURL,
    token: 'token',
    fetch: async (_url, options) => {
      body = decodeAsServer(options.body);
      return respond(envelope({ result: {} }));
    },
  });
  await client.integration('agent').invoke('start-run/v1', { prompt: 'hi' }, { sendAs: 'body' });
  assert.deepEqual(body, { action: 'start-run', actionVersion: 'v1', body: { prompt: 'hi' } });
  await assert.rejects(
    () => client.integration('agent').invoke('start-run/v1', {}, { sendAs: 'raw' }),
    (error) => error instanceof ActionsClientError && error.failureKind === 'configuration',
  );
});

test('reads RAILGRID_ACTIONS_BASE_URL and sends no tenant headers', async () => {
  const prior = process.env.RAILGRID_ACTIONS_BASE_URL;
  try {
    process.env.RAILGRID_ACTIONS_BASE_URL = actionsBaseURL;
    let request;
    const client = createActionsClient({
      token: 'token',
      fetch: async (url, options) => {
        request = { url, options };
        return respond(envelope());
      },
    });
    await client.integration('sales').invoke('lookup/v1');
    assert.equal(request.url, `${actionsBaseURL}/sales`);
    assert.deepEqual(Object.keys(request.options.headers).sort(), ['Accept', 'Authorization', 'Content-Type']);
    assert.deepEqual(decodeAsServer(request.options.body).input, {});
  } finally {
    if (prior === undefined) delete process.env.RAILGRID_ACTIONS_BASE_URL;
    else process.env.RAILGRID_ACTIONS_BASE_URL = prior;
  }
});

test('accepts the base URL under a path prefix kcp is served under', async () => {
  const prefixed = 'https://console.example:6443/kcp/clusters/abc123/apis/apps.ai.railgrid.ai/v1alpha1/projects/team.apps/integration-actions';
  let url;
  const client = createActionsClient({
    baseURL: prefixed, token: 'token',
    fetch: async (u) => { url = u; return respond(envelope()); },
  });
  await client.integration('sales').invoke('lookup/v1');
  assert.equal(url, `${prefixed}/sales`);
});

test('rejects non-loopback HTTP unless explicitly enabled for local tests', () => {
  assert.throws(
    () => createActionsClient({ baseURL: actionsBaseURL.replace('https:', 'http:'), token: 'token' }),
    (error) => error instanceof ActionsClientError && error.code === 'invalid_config',
  );
  assert.doesNotThrow(() => createActionsClient({
    baseURL: 'http://127.0.0.1:8080/clusters/cluster-a/apis/apps.ai.railgrid.ai/v1alpha1/projects/demo/integration-actions',
    token: 'token', allowInsecureLoopback: true,
  }));
});

test('requires a project integration-actions verb address', () => {
  for (const baseURL of [
    // v1's App Studio group is not v2's.
    'https://kcp.example/clusters/cluster-a/apis/ai.railgrid.ai/v1alpha1/projects/demo/integration-actions',
    'https://kcp.example/services/providers/app-studio',
    'https://kcp.example/clusters/cluster-a/apis/apps.ai.railgrid.ai/v1alpha1/projects/demo/integration-actions/sales',
    'https://kcp.example/clusters//cluster-a/apis/apps.ai.railgrid.ai/v1alpha1/projects/demo/integration-actions',
    'https://kcp.example/clusters/root:tenant/apis/apps.ai.railgrid.ai/v1alpha1/projects/demo/integration-actions',
    'https://kcp.example/clusters/cluster-a/apis/apps.ai.railgrid.ai/v1alpha1/sessions/demo/integration-actions',
    'https://kcp.example/../clusters/cluster-a/apis/apps.ai.railgrid.ai/v1alpha1/projects/demo/integration-actions',
    'https://kcp.example/x%2Fy/clusters/cluster-a/apis/apps.ai.railgrid.ai/v1alpha1/projects/demo/integration-actions',
    'https://user:pw@kcp.example/clusters/cluster-a/apis/apps.ai.railgrid.ai/v1alpha1/projects/demo/integration-actions',
    `${actionsBaseURL}?x=1`,
    '',
  ]) {
    assert.throws(
      () => createActionsClient({ baseURL, token: 'token' }),
      (error) => error instanceof ActionsClientError && error.failureKind === 'configuration',
      `baseURL unexpectedly accepted: ${baseURL}`,
    );
  }
});

test('validates aliases and actions with the add-on\'s identifier rule', async () => {
  const client = createActionsClient({ baseURL: actionsBaseURL, token: 'token', fetch: async () => respond(envelope()) });
  for (const alias of ['', '9sales', 'a/b', 'x'.repeat(64)]) {
    assert.throws(() => client.integration(alias), (error) => error.code === 'invalid_request', alias);
  }
  for (const action of ['lookup', 'lookup/', '/v1', 'a/b/c', '1lookup/v1', 'lookup/1']) {
    await assert.rejects(() => client.integration('sales').invoke(action), (error) => error.code === 'invalid_request', action);
  }
  await assert.rejects(() => client.integration('sales').invoke('lookup/v1', 'text'), (error) => error.code === 'invalid_request');
});

test('returns the add-on envelope from invokeEnvelope', async () => {
  const client = createActionsClient({
    baseURL: actionsBaseURL, token: 'token',
    fetch: async () => respond(envelope({ result: { ok: true } }, 'trace-7')),
  });
  const env = await client.integration('sales').invokeEnvelope('lookup/v2', { key: 1 }, { requestID: 'trace-7' });
  assert.deepEqual(env, {
    requestID: 'trace-7', addon: 'apps', verb: 'integration-actions', resourceRef: projectRef, result: { ok: true },
  });
});

test('sends requestID as X-Request-ID and bounds it', async () => {
  let headers;
  const client = createActionsClient({
    baseURL: actionsBaseURL, token: 'token',
    fetch: async (_url, options) => { headers = options.headers; return respond(envelope()); },
  });
  await client.integration('sales').invoke('lookup/v1', {}, { requestID: 'corr-1' });
  assert.equal(headers['X-Request-ID'], 'corr-1');
  await assert.rejects(
    () => client.integration('sales').invoke('lookup/v1', {}, { requestID: 'x'.repeat(161) }),
    (error) => error.code === 'invalid_config',
  );
});

test('refreshes a dynamic credential once after a kcp 401', async () => {
  const calls = [];
  const requests = [];
  const client = createActionsClient({
    baseURL: actionsBaseURL,
    getToken: async ({ forceRefresh }) => {
      calls.push(forceRefresh);
      return forceRefresh ? 'fresh-token' : 'stale-token';
    },
    fetch: async (_url, options) => {
      requests.push(options.headers.Authorization);
      if (requests.length === 1) {
        return respond({ kind: 'Status', apiVersion: 'v1', status: 'Failure', message: 'Unauthorized', reason: 'Unauthorized', code: 401 }, 401);
      }
      return respond(envelope());
    },
  });

  await client.integration('sales').invoke('lookup/v1');
  assert.deepEqual(calls, [false, true]);
  assert.deepEqual(requests, ['Bearer stale-token', 'Bearer fresh-token']);
});

test('does not retry a static credential', async () => {
  const prior = process.env.RAILGRID_ACTIONS_TOKEN_FILE;
  let calls = 0;
  try {
    process.env.RAILGRID_ACTIONS_TOKEN_FILE = '/unused/token-file';
    const client = createActionsClient({
      baseURL: actionsBaseURL,
      token: 'static-token',
      fetch: async () => {
        calls += 1;
        return respond({ kind: 'Status', message: 'Unauthorized' }, 401);
      },
    });
    await assert.rejects(
      () => client.integration('sales').invoke('lookup/v1'),
      (error) => error instanceof ActionsClientError
        && error.code === 'authentication_failed'
        && error.failureKind === 'authentication'
        && error.action === 'lookup/v1',
    );
    assert.equal(calls, 1);
  } finally {
    if (prior === undefined) delete process.env.RAILGRID_ACTIONS_TOKEN_FILE;
    else process.env.RAILGRID_ACTIONS_TOKEN_FILE = prior;
  }
});

test('re-reads the token file the platform replaces in place', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'railgrid-actions-sdk-'));
  const tokenPath = join(dir, 'token');
  const requests = [];
  try {
    await writeFile(tokenPath, 'first-token\n', { mode: 0o600 });
    const client = createActionsClient({
      baseURL: actionsBaseURL,
      tokenFile: tokenPath,
      fetch: async (_url, options) => {
        requests.push(options.headers.Authorization);
        if (requests.length === 2) return respond({ kind: 'Status', message: 'Unauthorized' }, 401);
        return respond(envelope());
      },
    });

    await client.integration('sales').invoke('query_table/v1');
    await writeFile(tokenPath, 'second-token\n', { mode: 0o600 });
    await client.integration('sales').invoke('query_table/v1');
    assert.deepEqual(requests, ['Bearer first-token', 'Bearer second-token', 'Bearer second-token']);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('uses RAILGRID_ACTIONS_TOKEN_FILE when no credential option is supplied', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'railgrid-actions-sdk-'));
  const tokenPath = join(dir, 'token');
  const prior = process.env.RAILGRID_ACTIONS_TOKEN_FILE;
  try {
    await writeFile(tokenPath, 'env-token\n', { mode: 0o600 });
    process.env.RAILGRID_ACTIONS_TOKEN_FILE = tokenPath;
    let authorization;
    const client = createActionsClient({
      baseURL: actionsBaseURL,
      fetch: async (_url, options) => {
        authorization = options.headers.Authorization;
        return respond(envelope());
      },
    });
    await client.integration('sales').invoke('query_table/v1');
    assert.equal(authorization, 'Bearer env-token');
  } finally {
    if (prior === undefined) delete process.env.RAILGRID_ACTIONS_TOKEN_FILE;
    else process.env.RAILGRID_ACTIONS_TOKEN_FILE = prior;
    await rm(dir, { recursive: true, force: true });
  }
});

test('reports a missing token file (no action approved yet) as a credential error', async () => {
  const client = createActionsClient({
    baseURL: actionsBaseURL,
    tokenFile: '/path/that/does/not/exist',
    fetch: async () => respond(envelope()),
  });
  await assert.rejects(
    () => client.integration('sales').invoke('query_table/v1'),
    (error) => error instanceof ActionsClientError
      && error.code === 'credential_file_unavailable'
      && error.failureKind === 'credentials',
  );
});

test('requires a credential and rejects v1 credential aliases', async () => {
  const prior = process.env.RAILGRID_ACTIONS_TOKEN_FILE;
  delete process.env.RAILGRID_ACTIONS_TOKEN_FILE;
  try {
    const client = createActionsClient({
      baseURL: actionsBaseURL, credentialProvider: () => 'ignored',
      fetch: async () => respond(envelope()),
    });
    await assert.rejects(
      () => client.integration('sales').invoke('query_table/v1'),
      (error) => error instanceof ActionsClientError && error.code === 'credential_required',
    );
    assert.throws(() => createActionsClient({ baseURL: actionsBaseURL, token: () => 'x' }), (error) => error.code === 'invalid_config');
  } finally {
    if (prior !== undefined) process.env.RAILGRID_ACTIONS_TOKEN_FILE = prior;
  }
});

test('turns an enveloped error into ActionError with the add-on\'s code and status', async () => {
  for (const { status, code, kind, retryable } of [
    { status: 403, code: 'Forbidden', kind: 'authorization', retryable: false },
    { status: 409, code: 'Conflict', kind: 'contract', retryable: false },
    { status: 404, code: 'NotFound', kind: 'route', retryable: false },
    { status: 400, code: 'BadRequest', kind: 'request', retryable: false },
    { status: 502, code: 'UpstreamUnavailable', kind: 'upstream', retryable: false },
    { status: 503, code: 'CatalogUnavailable', kind: 'upstream', retryable: true },
    // An action's own failure keeps the serving add-on's code and status.
    { status: 422, code: 'identity_conflict', kind: 'request', retryable: false },
  ]) {
    const client = createActionsClient({
      baseURL: actionsBaseURL, token: 'token',
      fetch: async () => respond(envelope({ error: { code, message: 'it failed', retryable } }, 'request-2'), status),
    });
    await assert.rejects(
      () => client.integration('sales').invoke('query_table/v1'),
      (error) => error instanceof ActionError
        && error.code === code
        && error.status === status
        && error.requestID === 'request-2'
        && error.failureKind === kind
        && error.retryable === retryable
        && error.action === 'query_table/v1'
        && error.actionVersion === 'v1'
        && error.message === 'it failed',
      `${status} ${code}`,
    );
  }
});

test('does not refresh or replay for an enveloped 401', async () => {
  const credentials = [];
  let calls = 0;
  const client = createActionsClient({
    baseURL: actionsBaseURL,
    getToken: async ({ forceRefresh }) => { credentials.push(forceRefresh); return 'token'; },
    fetch: async () => {
      calls += 1;
      return respond(envelope({ error: { code: 'Unauthorized', message: 'expired upstream credential', retryable: false } }), 401);
    },
  });
  await assert.rejects(
    () => client.integration('repository').invoke('commit/v1'),
    (error) => error instanceof ActionError && error.status === 401 && error.failureKind === 'authentication',
  );
  assert.equal(calls, 1);
  assert.deepEqual(credentials, [false]);
});

test('does not refresh or replay a malformed answer with envelope markers', async () => {
  const credentials = [];
  let calls = 0;
  const client = createActionsClient({
    baseURL: actionsBaseURL,
    getToken: async ({ forceRefresh }) => { credentials.push(forceRefresh); return 'token'; },
    fetch: async () => {
      calls += 1;
      return respond({ addon: 'apps', verb: 'integration-actions', error: { code: 'Unauthorized' } }, 401);
    },
  });
  await assert.rejects(
    () => client.integration('repository').invoke('commit/v1'),
    (error) => error instanceof ActionsClientError && !(error instanceof ActionError) && error.code === 'authentication_failed',
  );
  assert.equal(calls, 1);
  assert.deepEqual(credentials, [false]);
});

test('rejects v1 envelopes and other non-envelope answers', async () => {
  const v1 = createActionsClient({
    baseURL: actionsBaseURL, token: 'token',
    fetch: async () => respond({
      requestID: 'r', provider: 'databricks', action: 'query_table', actionVersion: 'v1',
      resourceRef: { name: 'orders', apiVersion: 'x/v1', kind: 'Table', resource: 'tables' }, result: {},
    }),
  });
  await assert.rejects(
    () => v1.integration('sales').invoke('query_table/v1'),
    (error) => error instanceof ActionsClientError && error.code === 'invalid_response',
  );

  const forbidden = createActionsClient({
    baseURL: actionsBaseURL, token: 'token',
    fetch: async () => respond({ kind: 'Status', message: 'projects "demo" is forbidden', reason: 'Forbidden', code: 403 }, 403),
  });
  await assert.rejects(
    () => forbidden.integration('sales').invoke('query_table/v1'),
    (error) => error instanceof ActionsClientError && !(error instanceof ActionError)
      && error.code === 'authorization_failed' && error.status === 403
      && error.message === 'projects "demo" is forbidden',
  );
});

test('classifies non-envelope failures by status', async () => {
  for (const expected of [
    { status: 404, code: 'route_not_found', kind: 'route' },
    { status: 401, code: 'authentication_failed', kind: 'authentication' },
    { status: 403, code: 'authorization_failed', kind: 'authorization' },
    { status: 409, code: 'conflict', kind: 'contract' },
    { status: 502, code: 'upstream_failed', kind: 'upstream' },
  ]) {
    const client = createActionsClient({
      baseURL: actionsBaseURL, token: 'token',
      fetch: async () => respond({ message: 'diagnostic' }, expected.status),
    });
    await assert.rejects(
      () => client.integration('sales').invoke('query_table/v1'),
      (error) => error.code === expected.code && error.failureKind === expected.kind && error.status === expected.status,
    );
  }
});

test('supports caller abort and local timeout with typed errors', async () => {
  const abortController = new AbortController();
  const abortClient = createActionsClient({
    baseURL: actionsBaseURL, token: 'token',
    fetch: async (_url, options) => new Promise((_resolve, reject) => {
      options.signal.addEventListener('abort', () => {
        const error = new Error('aborted');
        error.name = 'AbortError';
        reject(error);
      }, { once: true });
      abortController.abort();
    }),
  });
  await assert.rejects(
    () => abortClient.integration('sales').invoke('query_table/v1', {}, { signal: abortController.signal }),
    (error) => error instanceof ActionsClientError && error.code === 'aborted',
  );

  const timeoutClient = createActionsClient({
    baseURL: actionsBaseURL, token: 'token',
    fetch: async (_url, options) => new Promise((_resolve, reject) => {
      options.signal.addEventListener('abort', () => {
        const error = new Error('timed out');
        error.name = 'AbortError';
        reject(error);
      }, { once: true });
    }),
  });
  await assert.rejects(
    () => timeoutClient.integration('sales').invoke('query_table/v1', {}, { timeoutMs: 1 }),
    (error) => error instanceof ActionsClientError && error.code === 'timeout',
  );
});

test('talks to a loopback server over the real fetch', async () => {
  const seen = [];
  const server = createServer((req, res) => {
    let raw = '';
    req.on('data', (chunk) => { raw += chunk; });
    req.on('end', () => {
      seen.push({ method: req.method, url: req.url, auth: req.headers.authorization, body: decodeAsServer(raw) });
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(envelope({ result: { echoed: seen.at(-1).body.input } }, req.headers['x-request-id'] ?? 'generated')));
    });
  });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    const { port } = server.address();
    const client = createActionsClient({
      baseURL: `http://127.0.0.1:${port}/clusters/abc/apis/apps.ai.railgrid.ai/v1alpha1/projects/demo/integration-actions`,
      allowInsecureLoopback: true,
      token: 'token',
    });
    const result = await client.integration('sales').invoke('lookup/v1', { key: 'k' });
    assert.deepEqual(result, { echoed: { key: 'k' } });
    assert.deepEqual(seen, [{
      method: 'POST',
      url: '/clusters/abc/apis/apps.ai.railgrid.ai/v1alpha1/projects/demo/integration-actions/sales',
      auth: 'Bearer token',
      body: { action: 'lookup', actionVersion: 'v1', input: { key: 'k' } },
    }]);
  } finally {
    await new Promise((resolve) => server.close(resolve));
  }
});

test('fails closed when browser globals are present', () => {
  const priorWindow = globalThis.window;
  globalThis.window = {};
  try {
    assert.throws(
      () => createActionsClient({ baseURL: actionsBaseURL, token: 'token' }),
      /server-only/,
    );
  } finally {
    if (priorWindow === undefined) delete globalThis.window;
    else globalThis.window = priorWindow;
  }
});
