/**
 * Server-side client for a Railgrid App Studio project's approved integration
 * actions, through the apps add-on's `integration-actions` verb.
 */

/** The Project the `integration-actions` verb was invoked on. */
export interface ProjectReference {
  apiVersion: 'apps.ai.railgrid.ai/v1alpha1';
  kind: string;
  resource: 'projects';
  name: string;
}

export interface ActionErrorBody {
  code: string;
  message: string;
  retryable: boolean;
  details?: Record<string, unknown>;
}

/** The apps add-on's verb envelope, for a call that succeeded. */
export interface ActionEnvelope<TResult = unknown> {
  requestID: string;
  addon: 'apps';
  verb: 'integration-actions';
  resourceRef: ProjectReference;
  result: TResult;
}

export interface CredentialContext {
  /** True after kcp answered 401 without the add-on's envelope. */
  forceRefresh: boolean;
  signal?: AbortSignal;
}

export type CredentialProvider =
  (context: CredentialContext) => string | null | undefined | Promise<string | null | undefined>;

export interface ActionsRequestOptions {
  signal?: AbortSignal;
  timeoutMs?: number;
  /** Sent as X-Request-ID (at most 160 characters); the envelope echoes it. */
  requestID?: string;
  /**
   * How the action's payload is sent to the add-on that serves it: 'input'
   * (default) wraps it as `{"input": ...}`; 'body' sends it as the verb's
   * whole request, for add-ons whose verbs take it that way.
   */
  sendAs?: 'input' | 'body';
}

export type ActionsFailureKind =
  | 'configuration'
  | 'credentials'
  | 'route'
  | 'authentication'
  | 'authorization'
  | 'contract'
  | 'upstream'
  | 'network'
  | 'request';

export interface ActionsClientOptions extends ActionsRequestOptions {
  /**
   * The project's integration-actions verb. Defaults to RAILGRID_ACTIONS_BASE_URL:
   * `https://<kcp>[/<prefix>]/clusters/<cluster>/apis/apps.ai.railgrid.ai/v1alpha1/projects/<project>/integration-actions`.
   */
  baseURL?: string;
  /** Test/local-only escape hatch for HTTP loopback URLs. */
  allowInsecureLoopback?: boolean;
  /** A static bearer; it cannot be refreshed. */
  token?: string;
  /** Read on every request. Defaults to RAILGRID_ACTIONS_TOKEN_FILE. */
  tokenFile?: string;
  getToken?: CredentialProvider;
  fetch?: typeof globalThis.fetch;
}

export interface ActionsIntegration {
  invoke<TResult = unknown>(
    action: string,
    input?: object | null,
    options?: ActionsRequestOptions,
  ): Promise<TResult>;
  invokeEnvelope<TResult = unknown>(
    action: string,
    input?: object | null,
    options?: ActionsRequestOptions,
  ): Promise<ActionEnvelope<TResult>>;
}

export interface ActionsClientErrorOptions {
  name?: string;
  code?: string;
  status?: number;
  requestID?: string;
  action?: string;
  actionVersion?: string;
  retryable?: boolean;
  failureKind?: ActionsFailureKind;
  body?: unknown;
  cause?: unknown;
}

export class ActionsClientError extends Error {
  readonly name: string;
  readonly code: string;
  readonly status: number;
  readonly requestID: string;
  /** "<name>/<version>" of the action called. */
  readonly action: string;
  readonly actionVersion: string;
  readonly retryable: boolean;
  /** The failure stage, from the HTTP status or the local check that failed. */
  readonly failureKind: ActionsFailureKind;
  readonly body?: unknown;
  readonly cause?: unknown;

  constructor(message?: string, options?: ActionsClientErrorOptions);
}

/** A failure the apps add-on answered in its envelope's `error`. */
export class ActionError extends ActionsClientError {
  constructor(message?: string, options?: ActionsClientErrorOptions);
}

export class ActionsClient {
  readonly baseURL: string;

  constructor(options?: ActionsClientOptions);

  integration(alias: string): ActionsIntegration;
  invoke<TResult = unknown>(
    alias: string,
    action: string,
    input?: object | null,
    options?: ActionsRequestOptions,
  ): Promise<TResult>;
  invokeEnvelope<TResult = unknown>(
    alias: string,
    action: string,
    input?: object | null,
    options?: ActionsRequestOptions,
  ): Promise<ActionEnvelope<TResult>>;
}

export function createActionsClient(options?: ActionsClientOptions): ActionsClient;

export default createActionsClient;
