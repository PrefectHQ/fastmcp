import type { NodeStreamableHTTPServerTransport } from "@modelcontextprotocol/node";
import { hostHeaderValidation, originValidation } from "@modelcontextprotocol/node";
import type { OAuthServerProvider } from "@modelcontextprotocol/server-legacy/auth";
import { ProtocolError, ProtocolErrorCode, ResourceNotFoundError, Server, createMcpHandler, legacyStatelessFallback, isLegacyRequest, isJsonContentType, createRequestStateCodec, localhostAllowedHostnames, localhostAllowedOrigins, getOAuthProtectedResourceMetadataUrl, assertCompleteRequestPrompt, assertCompleteRequestResourceTemplate } from "@modelcontextprotocol/server";
import type { Transport, AuthInfo, Icon, ListToolsResult, GetPromptResult, CompleteRequestParams, CompleteResult, McpHttpHandler, LegacyHttpHandler, McpHandlerRequestOptions, CacheHint, CacheScope, RequestStateCodec, ServerContext, ServerEventBus, ServerExtension, ServerExtensionContext } from "@modelcontextprotocol/server";

// Not exported by @modelcontextprotocol/server (CacheableResultMethod is internal-only);
// mirrors its CACHEABLE_RESULT_METHODS literal union (SEP-2549 cacheable operations).
type CacheableResultMethod =
  | 'tools/list'
  | 'prompts/list'
  | 'resources/list'
  | 'resources/templates/list'
  | 'resources/read'
  | 'server/discover'
// The Skills extension's results carry the same cache fields; FastMCP sets them itself.
type SkillsCacheableMethod = 'skills/list' | 'skills/get'
import { GetSkillRequestParamsSchema, ListSkillsRequestParamsSchema, SKILLS_EXTENSION_ID } from '@modelcontextprotocol/core/ext/skills'
import { TASKS_EXTENSION_ID, declaresTasksExtension } from '@modelcontextprotocol/server/ext/tasks'
import { SkillRegistry } from '../skills/registry'
import type { SkillCatalog, SkillLoader, SkillSource } from '../skills/registry'
import type { StandardSchemaV1 } from '@standard-schema/spec'
import { parseTemplate as expandTemplate } from 'url-template'
import { randomUUID } from 'node:crypto'
import type { Readable, Writable } from 'node:stream'
import type { Server as HttpServer, IncomingMessage, ServerResponse } from 'node:http'
import type { AddressInfo, Socket } from 'node:net'
import { AuthorizationError } from './auth/types'
import { writeVerifierError } from './auth/httpError'
import type { TokenVerifier, AccessToken } from './auth/types'
import type { RequestVerifier } from './auth/types'
import { isRequestVerifier } from './auth/types'
import { getProtectedResource, protectedResourceRoute, bearerChallenge } from './auth/remote'
import type { BearerChallengeConfig } from './auth/remote'
import type { AuthCheck } from './auth/authorization'
import { BoundedEventStore, LEGACY_SSE_RETRY_MS } from './legacyEventStore'
import { contextStore, createContext, SESSION_CLOSE_CALLBACKS_KEY } from './context'
import type { McpContext } from './context'
import { resolveSensitiveHeaders, nodeRequestToHttpContext } from './httpContext'
import { CustomRouteRegistry, serveCustomRouteNode, writeMethodNotAllowed, resolveHealth } from './customRoutes'
import type { CustomRouteConfig, CustomRouteHandler, HealthOptions } from './customRoutes'
import { envBool } from './env'
import { runMiddlewareChain, LoggingMiddleware } from './middleware'
import type { Middleware } from './middleware'
import { applyTransformChain } from './transform'
import type { Transform, ToolView, ResourceView, PromptView, SynthesizedTool } from './transform'
import { AUTO_STRUCTURED_OUTPUT, convertResult, toJsonSchema, validateValue, ToolResult } from './tool'
import { isInputRequiredResult } from './mrtr'
import {
  attachResourceUiMeta,
  convertResourceResult,
  isUriTemplate,
  matchTemplate,
  ResourceResult,
} from './resource'
import type { ResourceConfig } from './resource'
import { UI_EXTENSION_KEY, UI_RESOURCE_MIME_TYPE, shouldServeUi } from './apps/types'
import type { UiToolMeta } from './apps/types'
import { convertPromptResult, PromptResult } from './prompt'
import type { PromptConfig } from './prompt'
import { normalizeCompletion, EMPTY_COMPLETION } from './completion'
import { corsPreflightHeaders, corsResponseHeaders, resolveCors } from './cors'
import type { CorsOptions, ResolvedCors } from './cors'
import { resolveLogger } from './logger'
import type { Logger, FrameworkLogLevel, ResolvedLogger } from './logger'
import { TracedServer, toolErrorResult } from './telemetry'
import { TaskRunner } from './tasks'
import type { TaskOptions } from './tasks'

function prefixResourceUri(uri: string, prefix: string): string {
  const idx = uri.indexOf('://')
  if (idx === -1) return `${prefix}/${uri}`
  return `${uri.slice(0, idx + 3)}${prefix}/${uri.slice(idx + 3)}`
}

export interface OAuthConfig {
  /** OAuth server provider implementing the authorization and token flow. */
  provider: OAuthServerProvider
  /**
   * Issuer URL for the OAuth server (used in metadata endpoints).
   * Defaults to the HTTP server's bound address when not specified.
   */
  issuerUrl?: URL
  /** Scopes supported by this server, advertised in OAuth metadata. */
  scopes?: string[]
}

export interface FastMCPOptions {
  name: string
  version?: string
  /**
   * Human-readable display name for clients and directories, such as
   * "Weather Service" for a server named `weather`. Clients fall back to
   * `name` when unset.
   */
  title?: string
  /** Short description of what the server helps an agent do. */
  description?: string
  /** Public website or documentation page for the server. */
  websiteUrl?: string
  /**
   * Icons clients can show for the server. A vector icon, or a raster icon of
   * at least 128px, renders well at every size.
   */
  icons?: Icon[]
  /**
   * Guidance for clients on how to use this server, such as which tools to
   * call first. Clients may add it to the model's context. Served on the
   * `initialize` result (2025 era) and the `server/discover` result
   * (2026-07-28). Omitted when unset.
   */
  instructions?: string
  /**
   * Bearer-token verifier, or a RequestVerifier for header-based
   * (trusted-proxy) deployments. See each type's docs. A RequestVerifier
   * applies to HTTP transports only; stdio's FASTMCP_CLI_AUTH_TOKEN needs a
   * TokenVerifier. Wrap either in `remoteAuth(...)` to also serve RFC 9728
   * protected resource metadata over HTTP. When both `oauth` and `auth` are
   * set, `oauth` serves the endpoint and `auth` is ignored.
   */
  auth?: TokenVerifier | RequestVerifier
  /** Full OAuth 2.1 server with Dynamic Client Registration support. */
  oauth?: OAuthConfig
  /**
   * HTTP request context tuning for `ctx.http`. `redactHeaders` adds names to
   * the sensitive set withheld from `ctx.http.headers` (defaults:
   * authorization, cookie, proxy-authorization, mcp-session-id); use it for
   * deployment-specific credentials such as a proxy shared-secret header.
   * `exposeHeaders` removes names from the set; it is the explicit, greppable
   * opt-out. Withheld names are listed in `ctx.http.redactedHeaderNames`.
   * Redaction applies to `ctx.http` only; a RequestVerifier always sees the
   * full wire headers.
   *
   * `cors` configures the CORS posture of the HTTP listener `run()` starts
   * (both serve paths): omitted or `true` serves the permissive defaults
   * (`Access-Control-Allow-Origin: *`), `false` disables CORS handling
   * entirely, and an object narrows it — see `CorsOptions`. Malformed
   * values throw here, at construction, for every transport. `fetch()` is
   * unaffected: the embedding framework owns CORS at its HTTP boundary.
   */
  http?: { redactHeaders?: string[]; exposeHeaders?: string[]; cors?: boolean | CorsOptions }
  /**
   * Sink for the framework's own diagnostic logs (lifecycle, warnings,
   * errors). `console` and Winston loggers satisfy the shape directly; see
   * the logging docs for a Pino adapter. Default: a built-in stderr logger
   * (styled on a TTY, plain single-line format otherwise). Client-facing MCP
   * logging (`ctx.log`) is a separate channel and is not affected. Do not use
   * `logger: console` with the stdio transport: `console.info` and
   * `console.debug` write to stdout, which carries the JSON-RPC stream on
   * that transport.
   */
  logger?: Logger
  /**
   * Minimum level for framework logs, applied before any logger (injected or
   * default) is called. Precedence: this option, then the FASTMCP_LOG_LEVEL
   * environment variable, then 'info'. 'silent' disables framework logging.
   * Malformed values throw here, at construction, for every transport.
   */
  logLevel?: FrameworkLogLevel
  /** Maximum number of tools returned per listTools page. Default: 50. */
  toolsPageSize?: number
  /** Maximum number of resources (or templates) returned per page. Default: 50. */
  resourcesPageSize?: number
  /** Maximum number of prompts returned per prompts/list page. Default: 50. */
  promptsPageSize?: number
  /** How a failing skill source affects discovery. Default: warn and keep healthy sources. */
  skillsErrorStrategy?: 'warn' | 'raise'
  /** Middleware applied to every request in registration order. */
  middleware?: Middleware[]
  /** Transforms applied to component list responses in registration order. */
  transforms?: Transform[]
  /**
   * Cache hints (`ttlMs` / `cacheScope`) for the 2026-07-28 protocol revision's
   * cacheable results (`tools/list`, `prompts/list`, `resources/list`,
   * `resources/templates/list`, `resources/read`, `server/discover`) and the
   * Skills extension's `skills/list` and `skills/get`, keyed by operation. Only affects modern (2026-07-28) responses — 2025-era responses
   * never carry these fields. Omitted operations (or omitting this option
   * entirely) keep the conservative defaults (`ttlMs: 0`, `cacheScope: 'private'`).
   * Applies uniformly per operation; per-resource cache hints are not currently
   * supported (that per-registration override is only available through the
   * SDK's high-level `McpServer.registerResource`, which FastMCP does not use).
   */
  cacheHints?: Partial<Record<CacheableResultMethod | SkillsCacheableMethod, CacheHint>>
  /**
   * HMAC-SHA256 integrity protection for multi-round-trip `requestState`
   * (protocol revision 2026-07-28) — see `ctx.requestState()` / `ctx.mintRequestState()`.
   * Backed by the SDK's `createRequestStateCodec`. When omitted, `requestState` passes
   * through unverified (the raw wire string) — the client can read and tamper with it,
   * so this MUST be configured for any flow whose `requestState` influences
   * authorization, resource access, or business logic.
   */
  requestState?: {
    /** HMAC secret. A `string` is UTF-8-encoded; MUST be at least 32 bytes (256 bits). */
    key: Uint8Array | string
    /** How long a minted `requestState` stays valid, in seconds. Default: 600 (10 minutes). */
    ttlSeconds?: number
    /** Binds a minted `requestState` to, e.g., the authenticated principal and/or the
     * originating method — a value minted under one binding is rejected when echoed
     * under a different one. See `RequestStateCodecOptions.bind`. */
    bind?: (ctx: ServerContext) => string
  }
  /**
   * Multi-round-trip (`inputRequired`) serving knobs (protocol revision 2026-07-28).
   * On 2026-era requests the client fulfils `input_required` returns directly; on
   * 2025-era connections the SDK's legacy shim fulfils them server-side (real
   * server→client requests + handler re-entry) — so handlers written with
   * `inputRequired(...)` serve both eras unchanged.
   */
  inputRequired?: {
    /** Handler re-entries per originating request before the shim fails (legacy era
     * only). Default: 8. */
    maxRounds?: number
    /** Per-leg timeout (ms) for the legacy shim's embedded server→client requests.
     * Default: 600_000 (10 minutes) — human-paced, deliberately above the 60s protocol default. */
    roundTimeoutMs?: number
    /** `false` disables the legacy shim: an `inputRequired(...)` return on a 2025-era
     * request fails loudly instead of being bridged. Default: true. */
    legacyShim?: boolean
  }
  /**
   * The change-event bus modern (2026-07-28) `subscriptions/listen` streams
   * subscribe to, and `tool()`/`resource()`/`prompt()` registration publishes
   * change events onto. Defaults to an in-process bus, which is correct for a
   * single server process. Supply your own `ServerEventBus` implementation over a
   * shared pub/sub backend (e.g. Redis) for a horizontally-scaled deployment,
   * where a `subscriptions/listen` stream and the request that changed the list it
   * cares about may land on different processes.
   */
  eventBus?: ServerEventBus
  /**
   * Whether the server advertises `listChanged` for tools, resources, and prompts.
   * Default: true.
   *
   * Set `false` when the component lists are fixed at startup, such as a server
   * served from a serverless function through `fetch()`. A modern (2026-07-28)
   * client then gets its `subscriptions/listen` request acknowledged and closed
   * at once, instead of holding the function open until its platform timeout.
   */
  listChanged?: boolean
  /**
   * DNS-rebinding protection for the HTTP listener started by `run()`: validates
   * the `Host` and `Origin` request headers (port-agnostic, by hostname) and rejects
   * mismatches with `403`. Defends localhost servers against a malicious web page
   * whose DNS rebinds to `127.0.0.1` (MCP transport security best practice).
   *
   * This option does not apply to `fetch()`, which has no bind address from which
   * to infer a trusted host. A framework embedding `fetch()` owns Host/Origin
   * validation at its HTTP boundary. stdio is unaffected.
   *
   * Default posture (option omitted): protection auto-enables when, and only when,
   * `run()` binds the HTTP server to a loopback host (`127.0.0.1`, `::1`,
   * `localhost`) — the deployment the attack targets. A server bound to a routable
   * interface (e.g. `0.0.0.0` or a public host) is left open by default, because a
   * localhost-only allowlist would reject its legitimate traffic; such deployments
   * must opt in with an explicit `allowedHosts`/`allowedOrigins` for their domain.
   */
  dnsRebinding?: {
    /** Force protection on (`true`) or off (`false`). Omit for the loopback-auto default. */
    enabled?: boolean
    /**
     * Allowed `Host` header hostnames (no port; IPv6 in brackets, e.g. `[::1]`).
     * Supplying this list also implies protection on. Default: `localhost`,
     * `127.0.0.1`, `[::1]`.
     */
    allowedHosts?: string[]
    /**
     * Allowed `Origin` header hostnames (a missing `Origin` always passes — non-browser
     * clients send none). Supplying this list also implies protection on. Default:
     * `localhost`, `127.0.0.1`, `[::1]`.
     */
    allowedOrigins?: string[]
  }
}

export interface RunOptions {
  transport?: 'stdio' | 'http'
  port?: number
  host?: string
  path?: string
  /**
   * Serve the legacy (2025-era) HTTP transport statelessly: a fresh server and
   * transport per request, no session registry, incoming `mcp-session-id`
   * ignored, and no session id issued. Use this behind a load balancer or on
   * serverless compute where consecutive requests reach different instances.
   *
   * Falls back to the `FASTMCP_STATELESS_HTTP` environment variable, then to
   * `false`. A valid value is ignored for the stdio transport, but a malformed
   * one still aborts stdio startup, deliberately. The modern (2026-07-28) era
   * is already stateless and is unaffected.
   */
  stateless?: boolean
  /**
   * Health endpoint on the HTTP listener `run()` starts — for Kubernetes
   * liveness/readiness probes and load-balancer checks. Off unless supplied:
   * `true` (or any object) enables it with defaults `path: '/healthz'`,
   * `status: 200`, `body: 'ok'` (`text/plain`); `enabled: false` (or `false`)
   * forces it off. Served before MCP auth, CORS, and the DNS-rebinding
   * guards, so probes need no credentials and may send a pod-IP Host header.
   * Sugar over `customRoute()` — registering your own route on the same path
   * is a startup error. Ignored on stdio (a malformed value still aborts
   * startup, like `stateless`) and never served through `fetch()`.
   */
  health?: boolean | HealthOptions
  /** Custom stdin stream for the stdio transport. Defaults to process.stdin. */
  stdin?: Readable
  /** Custom stdout stream for the stdio transport. Defaults to process.stdout. */
  stdout?: Writable
}

export interface ServerAddress {
  host: string
  port: number
  path: string
}

/**
 * Behavioral hints for a tool (MCP 2025-03-26). Advisory only — clients may use
 * them for UI/UX and safety decisions (e.g. auto-approving a read-only call); the
 * server does not enforce them. Per the MCP spec, annotations from an untrusted
 * server should not be relied upon.
 */
export interface ToolAnnotations {
  /** Human-readable title for display. */
  title?: string
  /** The tool does not modify its environment. Default: false. */
  readOnlyHint?: boolean
  /** The tool may perform destructive updates. Only meaningful when readOnlyHint is false. Default: true. */
  destructiveHint?: boolean
  /** Repeated calls with the same arguments have no additional effect. Only meaningful when readOnlyHint is false. Default: false. */
  idempotentHint?: boolean
  /** The tool may interact with an open world of external entities. Default: true. */
  openWorldHint?: boolean
}

export interface ToolConfig {
  /** Defaults to the handler function's name. */
  name?: string
  /** Human-readable display name shown in UIs. Takes precedence over `name` for display purposes. */
  title?: string
  /** Defaults to the tool name split into words (`getWeather` becomes `get weather`). */
  description?: string
  /** Behavioral hints for clients (MCP 2025-03-26). Forwarded verbatim in tools/list. */
  annotations?: ToolAnnotations
  /** Standard Schema validator for the tool's input arguments. Used for runtime validation. */
  input?: StandardSchemaV1
  /**
   * Explicit JSON Schema advertised to clients as `inputSchema`. Overrides auto-generation from
   * `input`. Use when you need JSON Schema features beyond what your validator auto-generates
   * (e.g. `examples`, `$comment`, per-property descriptions, or custom annotations).
   */
  inputSchema?: Record<string, unknown>
  /** Standard Schema validator for the tool's return value. Validated before result conversion. */
  output?: StandardSchemaV1
  /**
   * Explicit JSON Schema advertised to clients as `outputSchema`. Overrides auto-generation from
   * `output`. Use when you need JSON Schema features beyond what your validator auto-generates.
   */
  outputSchema?: Record<string, unknown>
  /** Execution timeout in milliseconds. No timeout by default. */
  timeout?: number
  /**
   * Run the tool in the background for a client that supports MCP tasks, which polls for the
   * result. Every other client gets the result as usual.
   *
   * @experimental Tasks may change in a minor release while the MCP extension settles.
   */
  task?: boolean | TaskOptions
  /** When true the tool is hidden from listTools and cannot be invoked via tools/call. */
  disabled?: boolean
  /** Arbitrary tags for server-side filtering. */
  tags?: string[]
  auth?: AuthCheck
  /** Apps extension — links this tool to a UI resource and controls visibility. */
  ui?: UiToolMeta
}

/** A tool config after registration, with `name` and `description` filled in. */
type ResolvedToolConfig = ToolConfig & Required<Pick<ToolConfig, 'name' | 'description'>>

/** The hints the SDK applies itself; it does not know the Skills methods. */
function sdkCacheHints(hints: Partial<Record<CacheableResultMethod | SkillsCacheableMethod, CacheHint>>): Partial<Record<CacheableResultMethod, CacheHint>> {
  const { 'skills/list': _list, 'skills/get': _get, ...rest } = hints
  return rest
}

function hasOutputSchema(config: ToolConfig): boolean {
  return config.output !== undefined || config.outputSchema !== undefined
}

function isResultEnvelope(value: unknown): boolean {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false
  const keys = Object.keys(value)
  return keys.length === 1 && keys[0] === 'result'
}

interface RegisteredTool {
  config: ResolvedToolConfig
  handler: (args: unknown) => unknown
  /**
   * Set on tools mirrored from a mounted child. The config keeps the child's
   * `input`/`output` validators so clients still receive the generated JSON
   * schemas, but only the child validates: the mirrored handler forwards the
   * raw arguments to the child, which runs its own validators and result
   * conversion. Validating again here would reject arguments and results the
   * child has already transformed.
   */
  delegatesValidation?: boolean
  /** The mounted child this tool mirrors. Unset for a tool registered here directly. */
  mountedFrom?: FastMCP
}

interface RegisteredResource {
  skillOwner?: object
  config: ResourceConfig
  handler: (params?: Record<string, string>) => unknown
  mountedFrom?: FastMCP
}

interface ResolvedPromptConfig extends Required<Pick<PromptConfig, 'name' | 'description'>> {
  title?: string
  arguments?: PromptConfig['arguments']
  disabled?: boolean
  timeout?: number
  tags?: string[]
  auth?: PromptConfig['auth']
}

interface RegisteredPrompt {
  config: ResolvedPromptConfig
  handler: (args?: Record<string, string>) => unknown
  mountedFrom?: FastMCP
}

interface Session {
  transport: NodeStreamableHTTPServerTransport
  server: Server
  state: Map<string, unknown>
}

/**
 * Per-session state key holding the set of resource URIs the connection has
 * subscribed to via `resources/subscribe`. Stored in the same per-session state
 * Map as `SESSION_CLOSE_CALLBACKS_KEY`, so it is torn down with the session (no
 * separate registry to leak). Only ever populated on legacy connections — the
 * modern era rejects the RPC at the wire seam before the handler runs.
 */
const RESOURCE_SUBSCRIPTIONS_KEY = '__fastmcp_resource_subscriptions'

/**
 * Guard message for `resources/subscribe`/`unsubscribe` on a stateless HTTP
 * server. The server withdraws the `resources.subscribe` capability (see
 * `_makeServer`), so a compliant client never calls these; this is the
 * refusal for a non-compliant client that calls them anyway.
 */
const STATELESS_SUBSCRIBE_ERROR =
  '[fastmcp] resources/subscribe and resources/unsubscribe are unavailable on a stateless HTTP server. ' +
  'A stateless server keeps no session, so a subscription has nowhere to live and no channel to deliver on. ' +
  'The server does not advertise the resources.subscribe capability; a compliant client will not call this.'

/** Converts a camelCase or PascalCase name to space-separated words. e.g. `getWeather` → `"get weather"` */
function inferDescription(name: string): string {
  return name
    .replace(/([A-Z])/g, ' $1')
    .replace(/[-_]+/g, ' ')
    .trim()
    .toLowerCase()
}

/** True when `host` is a loopback address `run()` can bind — the deployment DNS-rebinding targets. */
function isLoopbackHost(host: string): boolean {
  const h = host.toLowerCase()
  return h === '127.0.0.1' || h === 'localhost' || h === '::1' || h === '[::1]'
}

// Fired at most once per process: an HTTP serve on a routable host with no dnsRebinding
// config at all. Any explicit dnsRebinding option (even `enabled: false`) suppresses the
// warning — silence means the operator chose the open posture on purpose.
let _dnsRebindingWarned = false

/** @internal Test-only reset of the once-per-process DNS-rebinding warning guard. Not
 * re-exported from `fastmcp-ts/server` (index.ts names its exports). */
export function __resetDnsRebindingWarningForTests(): void {
  _dnsRebindingWarned = false
}

function toAccessToken(authInfo: AuthInfo | undefined): AccessToken | undefined {
  if (!authInfo) return undefined
  return {
    token: authInfo.token,
    clientId: authInfo.clientId || undefined,
    scopes: authInfo.scopes,
    expiresAt: authInfo.expiresAt,
    claims: authInfo.extra ?? {},
  }
}

// Cached result of verifying FASTMCP_CLI_AUTH_TOKEN once per process.
// undefined = not yet resolved; null = env var absent or verification failed.
let _cliEnvToken: AccessToken | null | undefined

async function resolveCliEnvToken(
  verifier: TokenVerifier | RequestVerifier | undefined,
  logger?: ResolvedLogger,
): Promise<AccessToken | undefined> {
  if (!verifier || !('verify' in verifier)) return undefined
  if (_cliEnvToken !== undefined) return _cliEnvToken ?? undefined
  const raw = process.env['FASTMCP_CLI_AUTH_TOKEN']
  if (!raw) { _cliEnvToken = null; return undefined }
  try {
    _cliEnvToken = await verifier.verify(raw)
    return _cliEnvToken
  } catch (err) {
    logger?.debug('FASTMCP_CLI_AUTH_TOKEN verification failed; continuing unauthenticated', { component: 'auth', error: err })
    _cliEnvToken = null
    return undefined
  }
}

async function runAuthCheck(check: AuthCheck, token: AccessToken | undefined): Promise<void> {
  if (!token) throw new ProtocolError(ProtocolErrorCode.InvalidRequest, 'Authentication required')
  try {
    await check(token)
  } catch (err) {
    if (err instanceof AuthorizationError) {
      throw new ProtocolError(ProtocolErrorCode.InvalidRequest, err.message)
    }
    throw err
  }
}

/** How long close() lets already-ended HTTP responses flush before dropping them. */
const HTTP_CLOSE_FLUSH_GRACE_MS = 2000

export class FastMCP {
  readonly name: string
  readonly version: string
  readonly title: string | undefined
  readonly description: string | undefined
  readonly websiteUrl: string | undefined
  readonly icons: Icon[] | undefined
  readonly instructions: string | undefined

  private _auth: TokenVerifier | RequestVerifier | undefined
  /** @internal Framework logger; used by same-package modules (proxy, openapi). Not public API. */
  readonly _logger: ResolvedLogger
  private _cors: ResolvedCors | null
  private _oauth: OAuthConfig | undefined
  private _sensitiveHeaders: Set<string>
  private _toolsPageSize: number
  private _resourcesPageSize: number
  private _tools = new Map<string, RegisteredTool>()
  private _outputSchemas = new WeakMap<ToolConfig, Promise<Record<string, unknown>>>()
  private _skillsErrorStrategy: 'warn' | 'raise' = 'warn'
  private readonly _mountedSkillChildren = new Set<FastMCP>()
  private readonly _skillRegistry = new SkillRegistry((error) => {
    if (this._skillsErrorStrategy === 'raise') throw error
    this._logger.warn('Skill source failed; serving healthy sources', { component: 'skills', error })
  })
  private readonly _skillOwnerUpdatedCallbacks: Array<(uri: string, owner: object) => void> = []
  private readonly _skillsRegisteredCallbacks: Array<() => void> = []
  private _skillResourceHandler?: (params?: Record<string, string>) => Promise<ResourceResult>
  private _staticResources = new Map<string, RegisteredResource>()
  private _templateResources = new Map<string, RegisteredResource>()
  private _prompts = new Map<string, RegisteredPrompt>()
  private _customRoutes = new CustomRouteRegistry()
  // The metadata route that run() registers for remoteAuth; close() removes it
  // so that a later run() can register it again.
  private _protectedResourceRoutePath: string | null = null
  private _promptsPageSize: number
  private _middleware: Middleware[]
  private _transforms: Transform[]
  private readonly _extensions: ServerExtension[] = []
  private _tasks: TaskRunner | undefined
  private _cacheHints: Partial<Record<CacheableResultMethod | SkillsCacheableMethod, CacheHint>> | undefined
  private _requestStateCodec: RequestStateCodec | undefined
  private _inputRequiredOptions: FastMCPOptions['inputRequired']
  private _eventBus: ServerEventBus | undefined
  private _listChanged: boolean
  private _dnsRebindingOptions: FastMCPOptions['dnsRebinding']
  // DNS-rebinding guards, resolved once per serve from _dnsRebindingOptions + the bind
  // host. null = protection off. Each returns false (and has already written a 403) when
  // it rejects; see the SDK's hostHeaderValidation/originValidation Node middleware.
  private _hostGuard: ((req: IncomingMessage, res: ServerResponse) => boolean) | null = null
  private _originGuard: ((req: IncomingMessage, res: ServerResponse) => boolean) | null = null
  private _primaryState = new Map<string, unknown>()
  private _httpServer: HttpServer | null = null
  private readonly _openResponses = new Set<ServerResponse>()
  private readonly _openSockets = new Set<Socket>()
  private _address: ServerAddress | null = null
  private _isRunning = false
  private _isClosing = false
  private _sessions = new Map<string, Session>()
  private _stateless = false
  // Primary server used by connect() (in-process transports — always 2025-era)
  private _primaryServer: Server
  // The pinned Server instance for a run({transport:'stdio'}) connection (2025- or
  // 2026-era, decided by serveStdio's opening handshake). Null unless serving stdio.
  private _stdioServer: Server | null = null
  // The state Map paired with `_stdioServer` for the current stdio connection.
  // Holds this connection's resource-subscription set; read by the resource-updated
  // fan-out. Null unless serving stdio.
  private _stdioState: Map<string, unknown> | null = null
  // Whether the current stdio connection negotiated the modern (2026-07-28) era.
  // Set by run()'s stdio factory; drives notifyResourceUpdated's stdio branch.
  private _stdioModern = false
  private _stdioHandle: { close(): Promise<void> } | null = null
  // Modern (2026-07-28) HTTP handler — one per FastMCP instance, lazily created.
  // Builds a fresh Server (via _makeServer) per request; see createMcpHandler.
  private _modernHandler: McpHttpHandler | null = null
  private _statelessLegacyHandler: LegacyHttpHandler | null = null

  private _toolRegisteredCallbacks: Array<(tool: RegisteredTool) => void> = []
  private _resourceRegisteredCallbacks: Array<(resource: RegisteredResource) => void> = []
  private _promptRegisteredCallbacks: Array<(prompt: RegisteredPrompt) => void> = []
  private _toolRemovedCallbacks: Array<(name: string) => void> = []
  private _resourceRemovedCallbacks: Array<(uri: string) => void> = []
  private _promptRemovedCallbacks: Array<(name: string) => void> = []
  private _proxyCloseCallbacks: Array<() => Promise<void>> = []
  private _mountedChildren = new Set<FastMCP>()

  constructor(options: FastMCPOptions) {
    this._skillsErrorStrategy = options.skillsErrorStrategy ?? 'warn'
    this.name = options.name
    this.version = options.version ?? '0.0.1'
    this.title = options.title
    this.description = options.description
    this.websiteUrl = options.websiteUrl
    this.icons = options.icons
    this.instructions = options.instructions
    this._logger = resolveLogger(options.logger, options.logLevel)
    this._auth = options.auth
    this._cors = resolveCors(options.http?.cors)
    this._oauth = options.oauth
    this._sensitiveHeaders = resolveSensitiveHeaders(options.http)
    this._toolsPageSize = options.toolsPageSize ?? 50
    this._resourcesPageSize = options.resourcesPageSize ?? 50
    this._promptsPageSize = options.promptsPageSize ?? 50
    this._middleware = options.middleware ? [...options.middleware] : []
    for (const mw of this._middleware) if (mw instanceof LoggingMiddleware) mw._bindLogger(this._logger)
    this._transforms = options.transforms ? [...options.transforms] : []
    this._cacheHints = options.cacheHints
    this._requestStateCodec = options.requestState
      ? createRequestStateCodec(options.requestState)
      : undefined
    this._inputRequiredOptions = options.inputRequired
    this._eventBus = options.eventBus
    this._listChanged = options.listChanged ?? true
    this._dnsRebindingOptions = options.dnsRebinding
    this._primaryServer = this._makeServer()
  }

  private _hasUiComponents(): boolean {
    for (const t of this._tools.values()) {
      if (t.config.ui) return true
    }
    for (const r of this._staticResources.values()) {
      if (r.config.ui || r.config.uri.startsWith('ui://')) return true
    }
    for (const r of this._templateResources.values()) {
      if (r.config.uri.startsWith('ui://')) return true
    }
    return false
  }

  // Discovery and wire projection must agree on the same schema, including
  // when a call arrives before tools/list or while conversion is in flight.
  private async _toolOutputSchema(config: ToolConfig) {
    if (config.outputSchema) return config.outputSchema
    if (!config.output) return undefined
    let schema = this._outputSchemas.get(config)
    if (!schema) {
      schema = toJsonSchema(config.output, `tool "${config.name}" output`, this._logger)
      this._outputSchemas.set(config, schema)
    }
    return schema
  }

  /**
   * Create a new Server instance with all request handlers wired up.
   *
   * `resources.subscribe` is advertised on both eras. On legacy it gates the
   * `resources/subscribe`/`unsubscribe` RPCs. On modern (2026-07-28) the same
   * capability gates the `subscriptions/listen` `resourceSubscriptions`
   * filter: the SDK's listen routers silently prune the filter from the
   * honored subset when the serving entry's capabilities omit `subscribe`,
   * so a modern server that supports per-resource updates MUST advertise it
   * (issue #88). The legacy RPCs are still physically absent from the modern
   * wire registry, so advertising the capability leaks no legacy-only
   * surface to a modern client.
   *
   * The `completions` capability follows the same shape: `completion/complete`
   * is in BOTH era wire registries (the legacy 2025-11-25 registry and the
   * modern 2026-07-28 `dispatchRequestSchemas`), and `completions` is a valid
   * key in both eras' ServerCapabilities schemas, so it is declared
   * unconditionally. The SDK also requires this capability to be present to
   * register the `completion/complete` handler
   * (`assertRequestHandlerCapability`).
   *
   * `stateless` withdraws the `resources.subscribe` capability. A stateless
   * server has no session for a subscription to live in and no channel to
   * deliver `notifications/resources/updated` on, so it must not claim the
   * capability.
   */
  private _makeServer(
    sessionState?: Map<string, unknown>,
    opts?: { stateless?: boolean },
  ): Server {
    const state = sessionState ?? this._primaryState
    // mimeTypes announces what fastmcp can serve, symmetric with the mimeTypes the
    // client is required to declare on its own extension entry (SEP-1865).
    const extensions = {
      ...(this._hasUiComponents() ? { [UI_EXTENSION_KEY]: { mimeTypes: [UI_RESOURCE_MIME_TYPE] } } : {}),
      ...(this._skillRegistry.enabled ? { [SKILLS_EXTENSION_ID]: {} } : {}),
    }
    const server = new TracedServer(
      {
        name: this.name,
        version: this.version,
        title: this.title,
        description: this.description,
        websiteUrl: this.websiteUrl,
        icons: this.icons,
      },
      {
        capabilities: { tools: { listChanged: this._listChanged }, resources: { listChanged: this._listChanged, ...(opts?.stateless ? {} : { subscribe: true }) }, prompts: { listChanged: this._listChanged }, logging: {}, completions: {}, ...(Object.keys(extensions).length ? { extensions } : {}) },
        ...(this.instructions !== undefined ? { instructions: this.instructions } : {}),
        ...(this._cacheHints ? { cacheHints: sdkCacheHints(this._cacheHints) } : {}),
        ...(this._requestStateCodec
          ? { requestState: { verify: this._requestStateCodec.verify.bind(this._requestStateCodec) } }
          : {}),
        ...(this._inputRequiredOptions ? { inputRequired: this._inputRequiredOptions } : {}),
      },
    )
    for (const mw of this._middleware) mw.setup?.(server)
    this._setupHandlers(server, state, opts)
    if (this._skillRegistry.enabled) this._setupSkills(server, state, opts)
    // Tasks that already started stay reachable after their tool is replaced or removed.
    if (this._tasks || [...this._tools.values()].some((tool) => tool.config.task)) this._setupTasks(server, state, opts)
    for (const extension of this._extensions) this._setupExtension(extension, server, state, opts)
    return server
  }

  private async _requestContext(server: Server, sdkCtx: ServerContext, state: Map<string, unknown>, opts?: { stateless?: boolean }): Promise<McpContext> {
    return createContext(server, sdkCtx, await this._resolveToken(sdkCtx.http?.authInfo), state,
      this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)
  }

  /**
   * The SDK sets extensions up only through `McpServer`, so this gives an extension the
   * same context for our `Server`. Its request methods run inside our middleware chain.
   */
  private _setupExtension(extension: ServerExtension, server: Server, state: Map<string, unknown>, opts?: { stateless?: boolean }): void {
    const { id } = extension
    const advertise: ServerExtensionContext['capability'] = (settings) => server.registerCapabilities({ extensions: { [id]: settings } })
    advertise({})
    const pending = extension.setup({
      mcp: { server } as ServerExtensionContext['mcp'],
      capability: advertise,
      require: (required) => {
        if (!this._extensions.some((other) => other.id === required)) throw new Error(`Extension "${id}" needs "${required}". Add that extension first.`)
      },
      use: (method, middleware) => { server.use(method, middleware) },
      setRequestHandler: (method, schemas, handler) => {
        server.assertCanSetRequestHandler(method)
        server.setRequestHandler(method, schemas, async (params, sdkCtx) => {
          const ctx = await this._requestContext(server, sdkCtx, state, opts)
          return contextStore.run(ctx, () => runMiddlewareChain(this._middleware, method, params, ctx, async () => handler(params, sdkCtx)))
        })
      },
    })
    if (pending) throw new TypeError(`Extension "${id}" has an async setup, which FastMCP does not support.`)
  }

  /** Answer a call to a `task` tool with a task, and make the call itself in the background. */
  private _setupTasks(server: Server, state: Map<string, unknown>, opts?: { stateless?: boolean }): void {
    const tasks = (this._tasks ??= new TaskRunner())
    this._setupExtension(tasks.extension, server, state, opts)
    server.use('tools/call', async (request, sdkCtx, next) => {
      const { name } = request.params as { name: string }
      const tool = this._findTool(name)
      if (!tool?.config.task || tool.config.disabled || !declaresTasksExtension(sdkCtx)) return next(request, sdkCtx)
      // The call checks this again. A caller who may not use the tool gets the error now, not a failed task.
      if (tool.config.auth) await runAuthCheck(tool.config.auth, await this._resolveToken(sdkCtx.http?.authInfo))
      const options = tool.config.task === true ? {} : tool.config.task
      return tasks.start(sdkCtx, options, (taskCtx) => next(request, taskCtx))
    })
  }

  private _setupSkills(server: Server, state: Map<string, unknown>, opts?: { stateless?: boolean }): void {
    const context = (sdkCtx: ServerContext) => this._requestContext(server, sdkCtx, state, opts)
    server.setRequestHandler('skills/list', { params: ListSkillsRequestParamsSchema }, async (params, sdkCtx) => {
      if (server.getNegotiatedProtocolVersion() !== '2026-07-28') throw new ProtocolError(ProtocolErrorCode.MethodNotFound, 'Skills require a modern connection')
      const ctx = await context(sdkCtx)
      return contextStore.run(ctx, () => runMiddlewareChain(this._middleware, 'skills/list', params, ctx, async () => {
        const entries = await this._visibleSkills(ctx)
        const cursor = params.cursor ? Buffer.from(params.cursor, 'base64url').toString() : undefined
        const index = cursor === undefined ? -1 : entries.findIndex((entry) => entry.uri === cursor)
        if (cursor !== undefined && index < 0) throw new ProtocolError(ProtocolErrorCode.InvalidParams, 'Invalid or expired cursor')
        const page = entries.slice(index + 1, index + 1 + this._resourcesPageSize)
        return { skills: page, ...this._skillsCacheHint('skills/list'), resultType: 'complete',
          ...(index + 1 + page.length < entries.length ? { nextCursor: Buffer.from(page.at(-1)!.uri).toString('base64url') } : {}) }
      }))
    })
    server.setRequestHandler('skills/get', { params: GetSkillRequestParamsSchema }, async (params, sdkCtx) => {
      if (server.getNegotiatedProtocolVersion() !== '2026-07-28') throw new ProtocolError(ProtocolErrorCode.MethodNotFound, 'Skills require a modern connection')
      const ctx = await context(sdkCtx)
      return contextStore.run(ctx, () => runMiddlewareChain(this._middleware, 'skills/get', params, ctx, async () => {
        const entry = (await this._visibleSkills(ctx, params.uri)).find((entry) => entry.uri === params.uri)
        if (!entry) throw new ProtocolError(ProtocolErrorCode.InvalidParams, `Unknown skill URI: ${params.uri}`)
        return { skill: entry, ...this._skillsCacheHint('skills/get'), resultType: 'complete' }
      }))
    })
  }

  private _skillsCacheHint(method: SkillsCacheableMethod): { ttlMs: number; cacheScope: CacheScope } {
    const hint = this._cacheHints?.[method]
    return { ttlMs: hint?.ttlMs ?? 0, cacheScope: hint?.cacheScope ?? 'private' }
  }

  private _visibleSkills(ctx: McpContext, uri?: string) {
    return this._skillRegistry.visible(ctx, async (source, uri) => {
      const resolved = this._resolveResource(uri)
      if (!resolved || resolved.resource.config.disabled || (resolved.resource.handler !== this._skillResourceHandler && (!source.owner || resolved.resource.skillOwner !== source.owner))) return false
      const view = applyTransformChain<ResourceView>({ uri, name: uri, tags: [] }, this._transforms, (t, v) => t.transformResource?.(v))
      if (!view || view.uri !== uri) return false
      try {
        await this._skillRegistry.authorize(source, ctx, uri)
        for (const mw of this._middleware) await mw.checkResourceAccess?.(uri, ctx)
        return true
      } catch (error) {
        if (error instanceof AuthorizationError) return false
        throw error
      }
    }, uri)
  }

  /** Publish snapshots or load a catalog once per request. */
  skills(catalog: SkillCatalog | SkillLoader, options?: { auth?: AuthCheck }): this {
    this._skillRegistry.publish(catalog, options?.auth)
    this._enableSkillResources()
    return this
  }

  /** @internal Mark a proxied resource as served by the same backend as its skills. */
  _markSkillResourceOwner(uri: string, owner: object): void {
    const resource = this._staticResources.get(uri) ?? this._templateResources.get(uri)
    if (resource) {
      resource.skillOwner = owner
      for (const callback of this._skillOwnerUpdatedCallbacks) callback(uri, owner)
    }
  }

  /** @internal Register a source for composed and proxied skills. */
  _addSkillSource(source: SkillSource): void {
    this._skillRegistry.add(source)
    this._enableSkillResources()
  }

  private _enableSkillResources(): void {
    if (this._skillResourceHandler) return
    this._skillResourceHandler = async (params) => this._skillRegistry.read(`skill://${(params?.path ?? '').split('/').map(encodeURIComponent).join('/')}`, this.getContext())
    this._notifyResourceListChanged()
    for (const callback of this._skillsRegisteredCallbacks) callback()
  }

  private async _resolveToken(authInfo: AuthInfo | undefined): Promise<AccessToken | undefined> {
    return toAccessToken(authInfo) ?? await resolveCliEnvToken(this._auth, this._logger)
  }

  /** Find a tool by its transformed name, then fall back to the direct registry (for hidden/unaffected tools). */
  private _findTool(requestedName: string): RegisteredTool | undefined {
    if (this._transforms.length > 0) {
      for (const t of this._tools.values()) {
        const view = applyTransformChain<ToolView>(
          { name: t.config.name, description: t.config.description, tags: t.config.tags ?? [] },
          this._transforms,
          (tr, v) => tr.transformTool?.(v),
        )
        if (view && view.name === requestedName) return t
      }
    }
    return this._tools.get(requestedName)
  }

  private _setupHandlers(
    server: Server,
    sessionState: Map<string, unknown>,
    opts?: { stateless?: boolean },
  ): void {
    server.setRequestHandler('tools/list', async (req, sdkCtx) => {
      const token = await this._resolveToken(sdkCtx.http?.authInfo)
      const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)
      return contextStore.run(ctx, () =>
        runMiddlewareChain(this._middleware, 'tools/list', req.params, ctx, async () => {
          const clientIsUiCapable = shouldServeUi(ctx.clientCapabilities)

          const allVisible = (
            await Promise.all(
              [...this._tools.values()].map(async (t) => {
                if (t.config.disabled) return null
                // App-only tools are hidden from listTools (visible only inside the iframe)
                if (t.config.ui?.visibility && !t.config.ui.visibility.includes('model')) return null
                if (!t.config.auth) return t
                if (!token) return null
                try { await t.config.auth(token); return t } catch { return null }
              }),
            )
          ).filter((t): t is RegisteredTool => t !== null)

          const transformedTools = this._applyTransformsToTools(allVisible)
          const { resourceViews, promptViews } = await this._getVisibleViews(token)
          const synthesized = this._buildSynthesizedTools(resourceViews, promptViews)

          type ListEntry =
            | { kind: 'registered'; name: string; title: string | undefined; description: string; config: ToolConfig }
            | { kind: 'synthesized'; name: string; title: string | undefined; description: string; inputSchema: Record<string, unknown> | undefined }

          const allEntries: ListEntry[] = [
            ...transformedTools.map(
              (t): ListEntry => ({ kind: 'registered', name: t.name, title: t.title, description: t.description, config: t.config }),
            ),
            ...synthesized.map(
              (s): ListEntry => ({ kind: 'synthesized', name: s.name, title: s.title, description: s.description, inputSchema: s.inputSchema }),
            ),
          ]

          const pageSize = this._toolsPageSize
          const cursorName = req.params?.cursor
            ? Buffer.from(req.params.cursor, 'base64url').toString()
            : null
          let startIdx = 0
          if (cursorName !== null) {
            const idx = allEntries.findIndex((e) => e.name === cursorName)
            if (idx < 0) throw new ProtocolError(ProtocolErrorCode.InvalidParams, 'Invalid or expired cursor')
            startIdx = idx + 1
          }
          const page = allEntries.slice(startIdx, startIdx + pageSize)
          const nextCursor =
            startIdx + pageSize < allEntries.length
              ? Buffer.from(page[page.length - 1].name).toString('base64url')
              : undefined

          const tools = await Promise.all(
            page.map(async (entry) => {
              if (entry.kind === 'synthesized') {
                return {
                  name: entry.name,
                  ...(entry.title !== undefined ? { title: entry.title } : {}),
                  description: entry.description,
                  inputSchema: entry.inputSchema ?? { type: 'object' as const },
                }
              }
              const t = entry.config
              const inputSchema =
                t.inputSchema ??
                (t.input
                  ? await toJsonSchema(t.input, `tool "${t.name}" input`, this._logger, 'input')
                  : { type: 'object' as const })
              const outputSchema = await this._toolOutputSchema(t)
              const uiMeta = clientIsUiCapable && t.ui
                ? {
                    resourceUri: t.ui.resourceUri ?? `ui://${t.name}`,
                    ...(t.ui.visibility ? { visibility: t.ui.visibility } : {}),
                  }
                : undefined
              return {
                name: entry.name,
                ...(entry.title !== undefined ? { title: entry.title } : {}),
                description: entry.description,
                inputSchema,
                ...(outputSchema ? { outputSchema } : {}),
                ...(t.annotations ? { annotations: t.annotations } : {}),
                ...(uiMeta ? { _meta: { ui: uiMeta } } : {}),
              }
            }),
          )

          // Cast: our JSON Schema generation (toJsonSchema / user-supplied inputSchema) is
          // typed loosely as Record<string, unknown>, while the SDK's Tool type is inferred
          // from a strict Zod schema requiring a literal `type: 'object'` root. The generated
          // schemas satisfy this at runtime (see tool.ts); this is a static-typing gap only.
          return { tools, ...(nextCursor ? { nextCursor } : {}) } as ListToolsResult
        }),
      )
    })

    server.setRequestHandler('tools/call', async (req, sdkCtx) => {
      const requestedName = req.params.name
      const token = await this._resolveToken(sdkCtx.http?.authInfo)

      // Check synthesized tools first
      const { resourceViews, promptViews } = await this._getVisibleViews(token)
      const synthesizedList = this._buildSynthesizedTools(resourceViews, promptViews)
      const synthTool = synthesizedList.find((s) => s.name === requestedName)
      if (synthTool) {
        if (synthTool.auth) await runAuthCheck(synthTool.auth, token)
        const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)
        try {
          return await contextStore.run(ctx, () =>
            runMiddlewareChain(this._middleware, 'tools/call', req.params, ctx, async () => {
              let executePromise: Promise<unknown> = Promise.resolve(
                synthTool.handler(req.params.arguments ?? {}),
              )
              if (synthTool.timeout) {
                const ms = synthTool.timeout
                let timer!: ReturnType<typeof setTimeout>
                const timeoutPromise = new Promise<never>((_, reject) => {
                  timer = setTimeout(
                    () => reject(new Error(`Tool "${requestedName}" timed out after ${ms}ms`)),
                    ms,
                  )
                })
                executePromise = Promise.race([executePromise, timeoutPromise]).finally(() =>
                  clearTimeout(timer),
                )
              }
              return convertResult(await executePromise, opts?.stateless, this._logger)
            }),
          )
        } catch (err) {
          if (err instanceof ProtocolError) throw err
          return toolErrorResult(err)
        }
      }

      const tool = this._findTool(requestedName)
      if (!tool || tool.config.disabled) {
        throw new ProtocolError(ProtocolErrorCode.InvalidParams, `Unknown tool: "${requestedName}"`)
      }

      if (tool.config.auth) await runAuthCheck(tool.config.auth, token)

      const resolvedTool = tool
      const rawArgs: unknown = req.params.arguments ?? {}
      const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)

      try {
        const declaredOutput = hasOutputSchema(resolvedTool.config)
        let automaticOutput = false
        const result = await contextStore.run(ctx, () =>
          runMiddlewareChain(this._middleware, 'tools/call', req.params, ctx, async () => {
            const args = resolvedTool.config.input && !resolvedTool.delegatesValidation
              ? await validateValue(resolvedTool.config.input, rawArgs)
              : rawArgs

            let executePromise: Promise<unknown> = Promise.resolve(resolvedTool.handler(args))

            if (resolvedTool.config.timeout) {
              const ms = resolvedTool.config.timeout
              let timer!: ReturnType<typeof setTimeout>
              const timeoutPromise = new Promise<never>((_, reject) => {
                timer = setTimeout(
                  () => reject(new Error(`Tool "${requestedName}" timed out after ${ms}ms`)),
                  ms,
                )
              })
              executePromise = Promise.race([executePromise, timeoutPromise]).finally(() =>
                clearTimeout(timer),
              )
            }

            let resultValue = await executePromise
            if (
              resolvedTool.config.output &&
              !resolvedTool.delegatesValidation &&
              !isInputRequiredResult(resultValue)
            ) {
              resultValue = await validateValue(resolvedTool.config.output, resultValue)
            }
            const callResult = convertResult(resultValue, opts?.stateless, this._logger, declaredOutput)
            automaticOutput = AUTO_STRUCTURED_OUTPUT in callResult
            // Graceful degradation: a non-UI client gets the text fallback the Apps spec
            // requires, which content already holds, so only the render payload is dropped.
            // An output schema keeps structuredContent: the spec and the SDK client require it.
            const uiGateClosed =
              resolvedTool.config.ui !== undefined &&
              !shouldServeUi(ctx.clientCapabilities) &&
              !declaredOutput
            if (uiGateClosed && callResult.structuredContent !== undefined) {
              const { structuredContent: _dropped, ...textResult } = callResult
              return textResult
            }
            return callResult
          }),
        )
        // Project once at the wire boundary. Mounted tools and middleware caches
        // keep the natural value, independent of the requesting client's era.
        if (!declaredOutput || isInputRequiredResult(result) || result.isError || result.structuredContent === undefined) {
          return result
        }
        // Automatic results always have text. Leave explicit content blocks alone
        // when the SDK would otherwise append a text fallback.
        if (!result.content?.some((block) => block.type === 'text')) return result
        // An object under a union schema also needs the legacy { result } wrapper.
        // Leave it alone only when its author already wrapped it, which the shape
        // decides when neither this call nor the result records where it came from.
        const authorWrapped =
          !automaticOutput &&
          !(AUTO_STRUCTURED_OUTPUT in result) &&
          isResultEnvelope(result.structuredContent)
        const schema = authorWrapped
          ? undefined
          : await this._toolOutputSchema(resolvedTool.config)
        return server.projectCallToolResult(result, schema)
      } catch (err) {
        if (err instanceof ProtocolError) throw err
        return toolErrorResult(err)
      }
    })

    server.setRequestHandler('resources/list', async (req, sdkCtx) => {
      const token = await this._resolveToken(sdkCtx.http?.authInfo)
      const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)
      return contextStore.run(ctx, () =>
        runMiddlewareChain(this._middleware, 'resources/list', req.params, ctx, async () => {
          const allVisible = (
            await Promise.all(
              [...this._staticResources.values()].map(async (r) => {
                if (r.config.disabled) return null
                if (!r.config.auth) return r
                if (!token) return null
                try { await r.config.auth(token); return r } catch { return null }
              }),
            )
          ).filter((r): r is RegisteredResource => r !== null)

          if (this._skillRegistry.enabled) {
            for (const entry of await this._visibleSkills(ctx)) {
              if (entry.resources === 'dynamic') continue
              for (const file of [...entry.resources, ...(entry.resources.some((file) => file.uri === entry.uri.slice(0, -'SKILL.md'.length) + '_manifest') ? [] : [{ uri: entry.uri.slice(0, -'SKILL.md'.length) + '_manifest', size: 0 }])]) {
                if (allVisible.some((resource) => resource.config.uri === file.uri)) continue
                allVisible.push({ config: { uri: file.uri, name: file.uri, size: file.size,
                  ...(file.uri === entry.uri ? { description: entry.frontmatter.description, mimeType: 'text/markdown' } : {}) }, handler: this._skillResourceHandler! })
              }
            }
          }
          const transformedResources = this._applyTransformsToResources(allVisible)

          const pageSize = this._resourcesPageSize
          const cursorUri = req.params?.cursor
            ? Buffer.from(req.params.cursor, 'base64url').toString()
            : null
          let startIdx = 0
          if (cursorUri !== null) {
            const idx = transformedResources.findIndex((r) => r.uri === cursorUri)
            if (idx < 0) throw new ProtocolError(ProtocolErrorCode.InvalidParams, 'Invalid or expired cursor')
            startIdx = idx + 1
          }
          const page = transformedResources.slice(startIdx, startIdx + pageSize)
          const nextCursor =
            startIdx + pageSize < transformedResources.length
              ? Buffer.from(page[page.length - 1].uri).toString('base64url')
              : undefined

          const clientIsUiCapableRes = shouldServeUi(ctx.clientCapabilities)
          return {
            resources: page.map((r) => ({
              uri: r.uri,
              name: r.name,
              ...(r.config.title !== undefined ? { title: r.config.title } : {}),
              ...(r.config.description !== undefined ? { description: r.config.description } : {}),
              ...(r.config.mimeType !== undefined ? { mimeType: r.config.mimeType } : {}),
              ...(r.config.size !== undefined ? { size: r.config.size } : {}),
              ...(r.config.annotations !== undefined ? { annotations: r.config.annotations } : {}),
              ...(clientIsUiCapableRes && r.config.ui ? { _meta: { ui: r.config.ui } } : {}),
            })),
            ...(nextCursor ? { nextCursor } : {}),
          }
        }),
      )
    })

    server.setRequestHandler('resources/templates/list', async (req, sdkCtx) => {
      const token = await this._resolveToken(sdkCtx.http?.authInfo)
      const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)
      return contextStore.run(ctx, () =>
        runMiddlewareChain(this._middleware, 'resources/templates/list', req.params, ctx, async () => {
          const allVisible = (
            await Promise.all(
              [...this._templateResources.values()].map(async (r) => {
                if (r.config.disabled) return null
                if (!r.config.auth) return r
                if (!token) return null
                try { await r.config.auth(token); return r } catch { return null }
              }),
            )
          ).filter((r): r is RegisteredResource => r !== null)

          const transformedTemplates = this._applyTransformsToResourceTemplates(allVisible)

          const pageSize = this._resourcesPageSize
          const cursorUri = req.params?.cursor
            ? Buffer.from(req.params.cursor, 'base64url').toString()
            : null
          let startIdx = 0
          if (cursorUri !== null) {
            const idx = transformedTemplates.findIndex((r) => r.uri === cursorUri)
            if (idx < 0) throw new ProtocolError(ProtocolErrorCode.InvalidParams, 'Invalid or expired cursor')
            startIdx = idx + 1
          }
          const page = transformedTemplates.slice(startIdx, startIdx + pageSize)
          const nextCursor =
            startIdx + pageSize < transformedTemplates.length
              ? Buffer.from(page[page.length - 1].uri).toString('base64url')
              : undefined

          return {
            resourceTemplates: page.map((r) => ({
              uriTemplate: r.uri,
              name: r.name,
              ...(r.config.title !== undefined ? { title: r.config.title } : {}),
              ...(r.config.description !== undefined ? { description: r.config.description } : {}),
              ...(r.config.mimeType !== undefined ? { mimeType: r.config.mimeType } : {}),
              ...(r.config.annotations !== undefined ? { annotations: r.config.annotations } : {}),
            })),
            ...(nextCursor ? { nextCursor } : {}),
          }
        }),
      )
    })

    server.setRequestHandler('resources/read', async (req, sdkCtx) => {
      const requestedUri = req.params.uri
      const token = await this._resolveToken(sdkCtx.http?.authInfo)

      const resolved = this._resolveResource(requestedUri)
      if (!resolved || resolved.resource.config.disabled) {
        // ResourceNotFoundError stamps `data: { uri }` (exactly one key) and keeps the
        // -32602 code the SDK recognition contract requires, so a client can tell a
        // resource miss from a generic Invalid Params (task-9 Req 3; task-7 F1).
        throw new ResourceNotFoundError(requestedUri, `Unknown resource: "${requestedUri}"`)
      }
      const resource = resolved.resource
      const templateParams = resolved.templateParams

      if (resource.config.auth) await runAuthCheck(resource.config.auth, token)

      const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)

      for (const mw of this._middleware) await mw.checkResourceAccess?.(requestedUri, ctx)
      return contextStore.run(ctx, () =>
        runMiddlewareChain(this._middleware, 'resources/read', req.params, ctx, async () => {
          let executePromise: Promise<unknown> = Promise.resolve(resource!.handler(templateParams))

          if (resource!.config.timeout) {
            const ms = resource!.config.timeout
            let timer!: ReturnType<typeof setTimeout>
            const timeoutPromise = new Promise<never>((_, reject) => {
              timer = setTimeout(
                () => reject(new Error(`Resource "${requestedUri}" timed out after ${ms}ms`)),
                ms,
              )
            })
            executePromise = Promise.race([executePromise, timeoutPromise]).finally(() =>
              clearTimeout(timer),
            ) as Promise<unknown>
          }

          const result = await executePromise
          const converted = convertResourceResult(result, requestedUri, resource!.config.mimeType, opts?.stateless)
          return attachResourceUiMeta(converted, resource!.config.ui, shouldServeUi(ctx.clientCapabilities))
        }),
      )
    })

    // resources/subscribe / resources/unsubscribe (legacy era only).
    //
    // The 2026-07-28 wire registry omits both methods, so a modern connection
    // never reaches these handlers — the SDK rejects the method at the era seam
    // (-32601) before dispatch, and a modern client's own era guard rejects even
    // earlier. Both handshakes advertise `resources.subscribe: true` (see
    // _makeServer) — on legacy it licenses these RPCs; on modern it gates the
    // subscriptions/listen resourceSubscriptions filter instead.
    //
    // The subscription set lives in the connection's per-session state Map (the
    // same Map SESSION_CLOSE_CALLBACKS_KEY uses), so it is discarded when the
    // session closes — no separate registry to leak. Delivery of
    // `notifications/resources/updated` is driven by notifyResourceUpdated(uri),
    // the single change signal shared with the modern subscriptions/listen bus.
    //
    // Only resources/subscribe mirrors resources/read's resolve → not-found →
    // auth → context → middleware sequencing, so subscribe is indistinguishable
    // from read as an oracle. resources/unsubscribe skips resolution and auth: it
    // only removes uri from the caller's own subscription set, so an unknown or
    // forbidden uri is a harmless no-op, not an oracle — there is nothing to guard.
    server.setRequestHandler('resources/subscribe', async (req, sdkCtx) => {
      if (opts?.stateless) throw new ProtocolError(ProtocolErrorCode.MethodNotFound, STATELESS_SUBSCRIBE_ERROR)
      const uri = req.params.uri
      const token = await this._resolveToken(sdkCtx.http?.authInfo)

      // Resolve against the same lookup resources/read uses; an unknown or
      // disabled URI is a bad parameter (ResourceNotFoundError → -32602), matching
      // resources/read's not-found contract exactly.
      const resolved = this._resolveResource(uri)
      if (!resolved || resolved.resource.config.disabled) {
        throw new ResourceNotFoundError(uri, `Unknown resource: "${uri}"`)
      }
      const resource = resolved.resource

      // Enforce the resource's auth guard identically to resources/read (same
      // rejection). Without this, subscribe leaks an existence/activity oracle for a
      // URI that read (and resources/list) deliberately hides from an under-scoped
      // caller: `{}` for a real-but-forbidden URI vs -32602 for an unknown one.
      if (resource.config.auth) await runAuthCheck(resource.config.auth, token)

      const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)

      return contextStore.run(ctx, () =>
        runMiddlewareChain(this._middleware, 'resources/subscribe', req.params, ctx, async () => {
          let subs = sessionState.get(RESOURCE_SUBSCRIPTIONS_KEY) as Set<string> | undefined
          if (!subs) {
            subs = new Set<string>()
            sessionState.set(RESOURCE_SUBSCRIPTIONS_KEY, subs)
          }
          subs.add(uri)
          return {}
        }),
      )
    })

    server.setRequestHandler('resources/unsubscribe', async (req, sdkCtx) => {
      if (opts?.stateless) throw new ProtocolError(ProtocolErrorCode.MethodNotFound, STATELESS_SUBSCRIBE_ERROR)
      const uri = req.params.uri
      const token = await this._resolveToken(sdkCtx.http?.authInfo)
      const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)

      return contextStore.run(ctx, () =>
        runMiddlewareChain(this._middleware, 'resources/unsubscribe', req.params, ctx, async () => {
          const subs = sessionState.get(RESOURCE_SUBSCRIPTIONS_KEY) as Set<string> | undefined
          subs?.delete(uri)
          return {}
        }),
      )
    })

    server.setRequestHandler('prompts/list', async (req, sdkCtx) => {
      const token = await this._resolveToken(sdkCtx.http?.authInfo)
      const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)
      return contextStore.run(ctx, () =>
        runMiddlewareChain(this._middleware, 'prompts/list', req.params, ctx, async () => {
          const allVisible = (
            await Promise.all(
              [...this._prompts.values()].map(async (p) => {
                if (p.config.disabled) return null
                if (!p.config.auth) return p
                if (!token) return null
                try { await p.config.auth(token); return p } catch { return null }
              }),
            )
          ).filter((p): p is RegisteredPrompt => p !== null)

          const transformedPrompts = this._applyTransformsToPrompts(allVisible)

          const pageSize = this._promptsPageSize
          const cursorName = req.params?.cursor
            ? Buffer.from(req.params.cursor, 'base64url').toString()
            : null
          let startIdx = 0
          if (cursorName !== null) {
            const idx = transformedPrompts.findIndex((p) => p.name === cursorName)
            if (idx < 0) throw new ProtocolError(ProtocolErrorCode.InvalidParams, 'Invalid or expired cursor')
            startIdx = idx + 1
          }
          const page = transformedPrompts.slice(startIdx, startIdx + pageSize)
          const nextCursor =
            startIdx + pageSize < transformedPrompts.length
              ? Buffer.from(page[page.length - 1].name).toString('base64url')
              : undefined

          return {
            prompts: page.map((p) => ({
              name: p.name,
              ...(p.config.title !== undefined ? { title: p.config.title } : {}),
              description: p.description,
              // Strip the per-argument `complete` callback — it is a server-side
              // completion hook, not part of the advertised argument schema.
              ...(p.config.arguments?.length
                ? {
                    arguments: p.config.arguments.map((a) => ({
                      name: a.name,
                      ...(a.description !== undefined ? { description: a.description } : {}),
                      ...(a.required !== undefined ? { required: a.required } : {}),
                    })),
                  }
                : {}),
            })),
            ...(nextCursor ? { nextCursor } : {}),
          }
        }),
      )
    })

    server.setRequestHandler('prompts/get', async (req, sdkCtx) => {
      const requestedName = req.params.name
      let prompt: RegisteredPrompt | undefined
      if (this._transforms.length > 0) {
        for (const p of this._prompts.values()) {
          const view = applyTransformChain<PromptView>(
            { name: p.config.name, description: p.config.description, tags: p.config.tags ?? [] },
            this._transforms,
            (t, v) => t.transformPrompt?.(v),
          )
          if (view && view.name === requestedName) { prompt = p; break }
        }
      }
      if (!prompt) prompt = this._prompts.get(requestedName)

      if (!prompt || prompt.config.disabled) {
        throw new ProtocolError(ProtocolErrorCode.InvalidParams, `Unknown prompt: "${requestedName}"`)
      }

      const resolvedPrompt = prompt
      const token = await this._resolveToken(sdkCtx.http?.authInfo)
      if (resolvedPrompt.config.auth) await runAuthCheck(resolvedPrompt.config.auth, token)

      const suppliedArgs = req.params.arguments ?? {}
      for (const arg of resolvedPrompt.config.arguments ?? []) {
        if (arg.required && !(arg.name in suppliedArgs)) {
          throw new ProtocolError(
            ProtocolErrorCode.InvalidParams,
            `Missing required argument "${arg.name}" for prompt "${requestedName}"`,
          )
        }
      }

      const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)

      return contextStore.run(ctx, () =>
        runMiddlewareChain(this._middleware, 'prompts/get', req.params, ctx, async () => {
          let executePromise = Promise.resolve(resolvedPrompt.handler(suppliedArgs))
          if (resolvedPrompt.config.timeout) {
            const ms = resolvedPrompt.config.timeout
            let timer!: ReturnType<typeof setTimeout>
            const timeoutPromise = new Promise<never>((_, reject) => {
              timer = setTimeout(
                () => reject(new Error(`Prompt "${requestedName}" timed out after ${ms}ms`)),
                ms,
              )
            })
            executePromise = Promise.race([executePromise, timeoutPromise]).finally(() =>
              clearTimeout(timer),
            )
          }
          // Cast: the SDK infers the handler's return type as GetPromptResult |
          // InputRequiredResult (multi-round-trip); this handler only returns the
          // "complete" shape today. inputRequired(...) support lands separately.
          return convertPromptResult(await executePromise, opts?.stateless) as GetPromptResult
        }),
      )
    })

    // completion/complete — argument autocompletion for prompt arguments and
    // resource-template variables. Registered on every factory (both eras admit
    // the method; see _makeServer's `completions` capability note). Routes by the
    // request's ref type using the SDK's assert helpers (which narrow the request
    // after the `ref.type` switch has already established the branch), then
    // dispatches to _completePrompt / _completeResourceTemplate. Both mirror
    // prompts/get and resources/read: resolve → not-found (-32602) → auth → run,
    // so completion is no weaker an oracle than get/read and audit middleware
    // observes it.
    server.setRequestHandler('completion/complete', async (req, sdkCtx) => {
      const token = await this._resolveToken(sdkCtx.http?.authInfo)
      const ctx = createContext(server, sdkCtx, token, sessionState, this._requestStateCodec, opts?.stateless, this._sensitiveHeaders, this._logger)
      return contextStore.run(ctx, () =>
        runMiddlewareChain(this._middleware, 'completion/complete', req.params, ctx, async () => {
          const ref = req.params.ref
          if (ref.type === 'ref/prompt') {
            assertCompleteRequestPrompt(req)
            return this._completePrompt(req.params, token)
          }
          if (ref.type === 'ref/resource') {
            assertCompleteRequestResourceTemplate(req)
            return this._completeResourceTemplate(req.params, token)
          }
          throw new ProtocolError(
            ProtocolErrorCode.InvalidParams,
            `Invalid completion reference type: "${(ref as { type: string }).type}"`,
          )
        }),
      )
    })
  }

  /**
   * Resolve a `completion/complete` request against a prompt argument's completer.
   * Mirrors prompts/get's transform-aware lookup, not-found contract (-32602), and
   * auth check; an argument with no completer yields an empty list (SDK parity).
   */
  private async _completePrompt(
    params: CompleteRequestParams,
    token: AccessToken | undefined,
  ): Promise<CompleteResult> {
    const ref = params.ref as { type: 'ref/prompt'; name: string }
    let prompt: RegisteredPrompt | undefined
    if (this._transforms.length > 0) {
      for (const p of this._prompts.values()) {
        const view = applyTransformChain<PromptView>(
          { name: p.config.name, description: p.config.description, tags: p.config.tags ?? [] },
          this._transforms,
          (t, v) => t.transformPrompt?.(v),
        )
        if (view && view.name === ref.name) { prompt = p; break }
      }
    }
    if (!prompt) prompt = this._prompts.get(ref.name)

    if (!prompt || prompt.config.disabled) {
      throw new ProtocolError(ProtocolErrorCode.InvalidParams, `Unknown prompt: "${ref.name}"`)
    }
    if (prompt.config.auth) await runAuthCheck(prompt.config.auth, token)

    const arg = prompt.config.arguments?.find((a) => a.name === params.argument.name)
    if (!arg?.complete) return { completion: EMPTY_COMPLETION }

    const raw = await arg.complete(params.argument.value, params.context)
    return { completion: normalizeCompletion(raw) }
  }

  /**
   * Resolve a `completion/complete` request against a resource template's
   * per-variable completer. Mirrors resources/read's not-found contract (-32602)
   * and auth check; a variable with no completer yields an empty list. Following
   * the SDK's own high-level server, a `ref.uri` that names a registered STATIC
   * resource (not a template) is answered with an empty list rather than an error.
   */
  private async _completeResourceTemplate(
    params: CompleteRequestParams,
    token: AccessToken | undefined,
  ): Promise<CompleteResult> {
    const ref = params.ref as { type: 'ref/resource'; uri: string }
    let template = this._templateResources.get(ref.uri)
    if (!template && this._transforms.length > 0) {
      for (const r of this._templateResources.values()) {
        const view = applyTransformChain<ResourceView>(
          { uri: r.config.uri, name: r.config.name ?? r.config.uri, tags: r.config.tags ?? [], mimeType: r.config.mimeType, title: r.config.title },
          this._transforms,
          (t, v) => t.transformResourceTemplate?.(v),
        )
        if (view && view.uri === ref.uri) { template = r; break }
      }
    }

    if (!template || template.config.disabled) {
      // A concrete (non-template) resource URI is a valid ref with nothing to
      // complete — answer empty, matching the SDK's high-level server. But apply
      // resources/read's resolve → not-found → auth gate first, so a disabled or
      // auth-gated static resource is NOT an existence oracle: a hidden resource
      // must be indistinguishable from an unknown URI (task-11's subscribe standard).
      const staticResource = this._staticResources.get(ref.uri)
      if (staticResource && !staticResource.config.disabled) {
        // Enforce the resource's auth guard identically to resources/read (same
        // rejection). Without this, an auth-gated static resource answers `{}` here
        // while read rejects it — a caller could enumerate forbidden URIs.
        if (staticResource.config.auth) await runAuthCheck(staticResource.config.auth, token)
        return { completion: EMPTY_COMPLETION }
      }
      // Disabled or unknown: fall through to the identical not-found rejection, so a
      // disabled static resource is byte-indistinguishable from a URI that was never
      // registered (matches read's not-found code, -32602).
      throw new ProtocolError(ProtocolErrorCode.InvalidParams, `Unknown resource template: "${ref.uri}"`)
    }
    if (template.config.auth) await runAuthCheck(template.config.auth, token)

    const completer = template.config.complete?.[params.argument.name]
    if (!completer) return { completion: EMPTY_COMPLETION }

    const raw = await completer(params.argument.value, params.context)
    return { completion: normalizeCompletion(raw) }
  }

  private _notifyToolListChanged(): void {
    this._primaryServer.sendToolListChanged().catch(() => {})
    this._stdioServer?.sendToolListChanged().catch(() => {})
    for (const { server } of this._sessions.values()) {
      server.sendToolListChanged().catch(() => {})
    }
    // Modern (2026-07-28) HTTP requests are stateless per-request — there is no live
    // connection to push an unsolicited notification to. Delivery for subscribed
    // modern clients instead goes through the shared modern handler's own
    // subscriptions/listen bus (see _getModernHandler / FastMCPOptions.eventBus).
    // Optional chaining: a no-op until the first modern HTTP request creates the
    // handler — nothing to notify before then, so there is no reason to force it
    // into existence just to publish to an empty bus.
    this._modernHandler?.notify.toolsChanged()
  }

  private _notifyResourceListChanged(): void {
    this._primaryServer.sendResourceListChanged().catch(() => {})
    this._stdioServer?.sendResourceListChanged().catch(() => {})
    for (const { server } of this._sessions.values()) {
      server.sendResourceListChanged().catch(() => {})
    }
    this._modernHandler?.notify.resourcesChanged()
  }

  private _notifyPromptListChanged(): void {
    this._primaryServer.sendPromptListChanged().catch(() => {})
    this._stdioServer?.sendPromptListChanged().catch(() => {})
    for (const { server } of this._sessions.values()) {
      server.sendPromptListChanged().catch(() => {})
    }
    this._modernHandler?.notify.promptsChanged()
  }

  /**
   * Signal that a resource changed and any subscriber should re-read it. This is
   * the SINGLE change signal for resource updates across both eras — the legacy
   * per-session push and the modern subscriptions/listen bus are driven from here:
   *
   * - Legacy connections (primary / stdio / legacy HTTP sessions) that called
   *   `resources/subscribe` for `uri` are pushed `notifications/resources/updated`
   *   directly on their live session (subscription set kept in per-session state).
   * - The modern handler's bus (W3) is published to as well; it does its own
   *   per-stream filtering, delivering only to `subscriptions/listen` streams that
   *   opted in to this URI. Optional chaining keeps it a no-op until the first
   *   modern HTTP request has actually built the handler.
   * - A modern stdio connection is sent the notification unconditionally; the
   *   SDK's stdio listen router intercepts it and fans out per honored
   *   subscription (or drops it when no stream opted in to the URI).
   *
   * Unsubscribed sessions (and the modern streams that never opted in) receive
   * nothing, so calling this for a URI with no subscribers is safe and cheap.
   */
  notifyResourceUpdated(uri: string): void {
    const pushIfSubscribed = (server: Server, state: Map<string, unknown> | null): void => {
      const subs = state?.get(RESOURCE_SUBSCRIPTIONS_KEY) as Set<string> | undefined
      if (subs?.has(uri)) server.sendResourceUpdated({ uri }).catch(() => {})
    }
    pushIfSubscribed(this._primaryServer, this._primaryState)
    if (this._stdioServer) {
      // Modern stdio has no per-session subscription set: the SDK's stdio listen
      // router intercepts this outbound notification and delivers one stamped copy
      // per subscriptions/listen stream whose honored filter contains the URI
      // (dropping it when none match). Send unconditionally and let it filter.
      if (this._stdioModern) this._stdioServer.sendResourceUpdated({ uri }).catch(() => {})
      else pushIfSubscribed(this._stdioServer, this._stdioState)
    }
    for (const { server, state } of this._sessions.values()) pushIfSubscribed(server, state)
    this._modernHandler?.notify.resourceUpdated(uri)
  }

  /**
   * Resolve a requested URI to a registered resource, mirroring the lookup order
   * `resources/read` uses: exact static match, then original template match, then
   * (only when transforms are registered) transformed-static and
   * transformed-template matches. Returns the resource plus any template params, or
   * undefined when nothing matches. Disabled static resources are still returned by
   * exact match — callers apply the `disabled` check themselves (as read does), so
   * a hidden-but-known URI is a not-found, not a silent miss.
   */
  private _resolveResource(
    requestedUri: string,
  ): { resource: RegisteredResource; templateParams?: Record<string, string> } | undefined {
    let resource: RegisteredResource | undefined = this._staticResources.get(requestedUri)
    let templateParams: Record<string, string> | undefined

    // Direct template matching (original URIs — also handles hidden-but-callable resources)
    if (!resource) {
      for (const r of this._templateResources.values()) {
        if (r.config.disabled) continue
        const params = matchTemplate(r.config.uri, requestedUri)
        if (params !== null) { resource = r; templateParams = params; break }
      }
    }

    // Transformed static lookup
    if (!resource && this._transforms.length > 0) {
      for (const r of this._staticResources.values()) {
        if (r.config.disabled) continue
        const view = applyTransformChain<ResourceView>(
          { uri: r.config.uri, name: r.config.name ?? r.config.uri, tags: r.config.tags ?? [], mimeType: r.config.mimeType, title: r.config.title },
          this._transforms,
          (t, v) => t.transformResource?.(v),
        )
        if (view && view.uri === requestedUri) { resource = r; break }
      }
    }

    // Transformed template matching
    if (!resource && this._transforms.length > 0) {
      for (const r of this._templateResources.values()) {
        if (r.config.disabled) continue
        const view = applyTransformChain<ResourceView>(
          { uri: r.config.uri, name: r.config.name ?? r.config.uri, tags: r.config.tags ?? [], mimeType: r.config.mimeType, title: r.config.title },
          this._transforms,
          (t, v) => t.transformResourceTemplate?.(v),
        )
        if (view) {
          const params = matchTemplate(view.uri, requestedUri)
          if (params !== null) { resource = r; templateParams = params; break }
        }
      }
    }

    if (!resource && this._skillResourceHandler && requestedUri.startsWith('skill://')) {
      try { templateParams = { path: decodeURIComponent(requestedUri.slice('skill://'.length)) } } catch { return undefined }
      resource = { config: { uri: 'skill://{path*}', name: 'skills' }, handler: this._skillResourceHandler }
    }
    if (!resource) return undefined
    return { resource, templateParams }
  }

  // Overload: typed handler inferred from input schema
  tool<S extends StandardSchemaV1>(
    config: Omit<ToolConfig, 'input'> & { input: S },
    handler: (args: StandardSchemaV1.InferOutput<S>) => unknown,
  ): void
  // Overload: untyped handler
  tool(config: ToolConfig, handler: (args: Record<string, unknown>) => unknown): void
  // Implementation (handler typed as any to satisfy both overload signatures)
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  tool(config: ToolConfig, handler: (args: any) => any): void {
    const name = config.name ?? (handler as { name?: string }).name
    if (!name) throw new Error('Tool name must be provided in config or inferrable from the handler function name')
    const description = config.description ?? inferDescription(name)
    const registered: RegisteredTool = { config: { ...config, name, description }, handler }
    this._tools.set(name, registered)
    this._notifyToolListChanged()
    for (const cb of this._toolRegisteredCallbacks) cb(registered)
  }

  prompt(config: PromptConfig, handler: (args?: Record<string, string>) => unknown): void {
    const name = config.name ?? (handler as { name?: string }).name
    if (!name) throw new Error('Prompt name must be provided in config or inferrable from the handler function name')
    const description = config.description ?? inferDescription(name)
    const resolvedConfig: ResolvedPromptConfig = { ...config, name, description }
    this._registerPrompt({
      config: resolvedConfig,
      handler,
    })
  }

  resource(config: ResourceConfig, handler: (params?: Record<string, string>) => unknown): void {
    const registered: RegisteredResource = { config, handler }
    if (isUriTemplate(config.uri)) {
      this._templateResources.set(config.uri, registered)
    } else {
      this._staticResources.set(config.uri, registered)
    }
    this._notifyResourceListChanged()
    for (const cb of this._resourceRegisteredCallbacks) cb(registered)
  }

  /**
   * Register a custom HTTP route on the listener `run()` starts — e.g. a
   * Kubernetes liveness/readiness probe. The handler owns the whole exchange:
   * no MCP auth, no DNS-rebinding guards, and no CORS headers run in front of
   * it. Matching is exact-path (query string ignored); methods default to GET.
   * Routes never serve on stdio or through `fetch()` — a framework embedding
   * `fetch()` owns its own routing (same posture as `dnsRebinding`).
   */
  customRoute(config: CustomRouteConfig, handler: CustomRouteHandler): void {
    this._customRoutes.register(config, handler)
  }

  _removeTool(name: string): boolean {
    if (!this._tools.has(name)) return false
    this._tools.delete(name)
    this._notifyToolListChanged()
    for (const cb of this._toolRemovedCallbacks) cb(name)
    return true
  }

  _removeResource(uri: string): boolean {
    if (!this._staticResources.delete(uri) && !this._templateResources.delete(uri)) return false
    this._notifyResourceListChanged()
    for (const cb of this._resourceRemovedCallbacks) cb(uri)
    return true
  }

  _removePrompt(name: string): boolean {
    if (!this._prompts.has(name)) return false
    this._prompts.delete(name)
    this._notifyPromptListChanged()
    for (const cb of this._promptRemovedCallbacks) cb(name)
    return true
  }

  /** Add a transform to the pipeline. Applied to list responses in registration order. */
  transform(t: Transform): this {
    this._transforms.push(t)
    return this
  }

  /**
   * Dispatch a tool call through this server's middleware chain using an inherited context.
   * Used by parent servers to honour child-level middleware when routing mounted tool calls.
   */
  async _dispatchTool(
    name: string,
    rawArgs: unknown,
    ctx: McpContext,
  ) {
    const tool = this._tools.get(name)
    if (!tool || tool.config.disabled) {
      throw new ProtocolError(ProtocolErrorCode.InvalidParams, `Unknown tool: "${name}"`)
    }
    if (tool.config.auth) await runAuthCheck(tool.config.auth, ctx.auth)

    try {
      let automaticOutput = false
      const result = await contextStore.run(ctx, () =>
        runMiddlewareChain(this._middleware, 'tools/call', { name, arguments: rawArgs }, ctx, async () => {
          const args = tool.config.input && !tool.delegatesValidation
            ? await validateValue(tool.config.input, rawArgs)
            : rawArgs

          let executePromise: Promise<unknown> = Promise.resolve(tool.handler(args))
          if (tool.config.timeout) {
            const ms = tool.config.timeout
            let timer!: ReturnType<typeof setTimeout>
            const timeoutPromise = new Promise<never>((_, reject) => {
              timer = setTimeout(
                () => reject(new Error(`Tool "${name}" timed out after ${ms}ms`)),
                ms,
              )
            })
            executePromise = Promise.race([executePromise, timeoutPromise]).finally(() =>
              clearTimeout(timer),
            )
          }

          let resultValue = await executePromise
          if (
            tool.config.output &&
            !tool.delegatesValidation &&
            !isInputRequiredResult(resultValue)
          ) {
            resultValue = await validateValue(tool.config.output, resultValue)
          }
          // Deliberately no `stateless` argument here: this method has no per-server
          // `opts` in scope (it is only reached via `_mirrorTool`, for a mounted child),
          // and the stateless-ness that matters is the top-level server actually
          // serving the wire request, not this child. `_mirrorTool` passes an
          // InputRequiredResult straight through unwrapped, so it re-enters the
          // mounting parent's own top-level `convertResult(resultValue, opts?.stateless)`
          // call, which applies the guard with the correct flag.
          const callResult = convertResult(resultValue, undefined, this._logger, hasOutputSchema(tool.config))
          automaticOutput = AUTO_STRUCTURED_OUTPUT in callResult
          return callResult
        }),
      )
      // Child middleware may have cloned the marker away; the parent still needs it.
      return automaticOutput ? { ...result, [AUTO_STRUCTURED_OUTPUT]: true } : result
    } catch (err) {
      if (err instanceof ProtocolError) throw err
      return toolErrorResult(err)
    }
  }

  /**
   * Run a resource read through this server's middleware chain using an inherited context.
   * Returns the raw handler result so the parent can apply convertResourceResult with the
   * actual requested URI (important for template resources).
   */
  async _dispatchResource(
    uri: string,
    params: Record<string, string> | undefined,
    ctx: McpContext,
  ): Promise<unknown> {
    const resource = isUriTemplate(uri)
      ? this._templateResources.get(uri)
      : this._staticResources.get(uri)

    if (!resource || resource.config.disabled) {
      // See resources/read handler: ResourceNotFoundError carries data.uri so the
      // miss is recognisable per the SDK contract (task-9 Req 3; task-7 F1).
      throw new ResourceNotFoundError(uri, `Unknown resource: "${uri}"`)
    }
    if (resource.config.auth) await runAuthCheck(resource.config.auth, ctx.auth)
    const requestedUri = params ? expandTemplate(uri).expand(params) : uri
    for (const mw of this._middleware) await mw.checkResourceAccess?.(requestedUri, ctx)
    return contextStore.run(ctx, () =>
      runMiddlewareChain(this._middleware, 'resources/read', { uri }, ctx, async () => {
        let executePromise: Promise<unknown> = Promise.resolve(resource.handler(params))
        if (resource.config.timeout) {
          const ms = resource.config.timeout
          let timer!: ReturnType<typeof setTimeout>
          const timeoutPromise = new Promise<never>((_, reject) => {
            timer = setTimeout(
              () => reject(new Error(`Resource "${uri}" timed out after ${ms}ms`)),
              ms,
            )
          })
          executePromise = Promise.race([executePromise, timeoutPromise]).finally(() =>
            clearTimeout(timer),
          ) as Promise<unknown>
        }
        return await executePromise
      }),
    )
  }

  /**
   * Dispatch a prompt render through this server's middleware chain using an inherited context.
   */
  async _dispatchPrompt(
    name: string,
    args: Record<string, string>,
    ctx: McpContext,
  ) {
    const prompt = this._prompts.get(name)
    if (!prompt || prompt.config.disabled) {
      throw new ProtocolError(ProtocolErrorCode.InvalidParams, `Unknown prompt: "${name}"`)
    }
    if (prompt.config.auth) await runAuthCheck(prompt.config.auth, ctx.auth)

    for (const arg of prompt.config.arguments ?? []) {
      if (arg.required && !(arg.name in args)) {
        throw new ProtocolError(
          ProtocolErrorCode.InvalidParams,
          `Missing required argument "${arg.name}" for prompt "${name}"`,
        )
      }
    }

    return contextStore.run(ctx, () =>
      runMiddlewareChain(this._middleware, 'prompts/get', { name, arguments: args }, ctx, async () => {
        let executePromise = Promise.resolve(prompt.handler(args))
        if (prompt.config.timeout) {
          const ms = prompt.config.timeout
          let timer!: ReturnType<typeof setTimeout>
          const timeoutPromise = new Promise<never>((_, reject) => {
            timer = setTimeout(
              () => reject(new Error(`Prompt "${name}" timed out after ${ms}ms`)),
              ms,
            )
          })
          executePromise = Promise.race([executePromise, timeoutPromise]).finally(() =>
            clearTimeout(timer),
          )
        }
        // Deliberately no `stateless` argument — see the matching comment in
        // `_dispatchTool` above. `_mirrorPrompt` passes an InputRequiredResult
        // straight through unwrapped, so it re-enters the mounting parent's own
        // top-level `convertPromptResult(await executePromise, opts?.stateless)`
        // call, which applies the guard with the correct top-level flag.
        return convertPromptResult(await executePromise)
      }),
    )
  }

  private _mirrorTool(child: FastMCP, tool: RegisteredTool, prefix?: string): void {
    const originalName = tool.config.name
    const key = prefix ? `${prefix}_${originalName}` : originalName
    // The child re-registering its own tool replaces the mirror; any other owner is a collision.
    const existing = this._tools.get(key)
    if (existing && existing.mountedFrom !== child) throw new Error(`Tool name collision on mount: "${key}" is already registered`)
    // Keep the child's validators so listTools generates the same JSON schemas
    // the child advertises. The child stays the only validator: the parent
    // forwards the raw arguments and marks the mirrored tool accordingly.
    const forwardedConfig: ResolvedToolConfig = { ...tool.config, name: key }
    this.tool(forwardedConfig, (args: unknown) => {
      const parentCtx = contextStore.getStore()!
      // Inject prefix-aware tool name resolver so toolRef() inside the child resolves correctly.
      const childCtx: typeof parentCtx = prefix
        ? { ...parentCtx, resolveToolName: (name) => `${prefix}_${name}` }
        : parentCtx
      // _dispatchTool already ran the child's own convertResult, so its resolved
      // value is either a finished CallToolResult (wrap in ToolResult so the parent's
      // own convertResult passes it through unchanged) or an InputRequiredResult
      // (multi-round-trip escape hatch — already recognized directly by convertResult,
      // must not be wrapped).
      //
      // LOAD-BEARING for the stateless inputRequests guard: if this ever wraps an
      // InputRequiredResult too, the parent's top-level convertResult takes the
      // `instanceof ToolResult` branch instead of the `isInputRequiredResult` one, which
      // skips assertInputRequestsAllowedStateless (mrtr.ts) entirely — a stateless legacy
      // client would then receive an unusable inputRequests result with no error. See the
      // matching comment on `_dispatchTool` above (this method's counterpart on the other
      // side of the coupling).
      return child._dispatchTool(originalName, args, childCtx).then((result) =>
        isInputRequiredResult(result) ? result : new ToolResult(result),
      )
    })
    const mirrored = this._tools.get(key)!
    mirrored.delegatesValidation = true
    mirrored.mountedFrom = child
  }

  private _mirrorResource(child: FastMCP, resource: RegisteredResource, prefix?: string): void {
    if (resource.handler === child._skillResourceHandler) { this._mountSkills(child, prefix); return }
    const name = resource.config.name ?? resource.config.uri
    const originalUri = resource.config.uri
    const targetUri = prefix ? prefixResourceUri(originalUri, prefix) : originalUri
    const getMirrored = () => this._staticResources.get(targetUri) ?? this._templateResources.get(targetUri)
    const existing = getMirrored()
    if (existing && existing.mountedFrom !== child) {
      throw new Error(`Resource URI collision on mount: "${targetUri}" is already registered`)
    }
    const forwardedConfig: ResourceConfig = {
      ...resource.config,
      uri: targetUri,
      name: prefix ? `${prefix}_${name}` : name,
    }
    // Return the raw handler result so the parent's ReadResource handler can call
    // convertResourceResult with the actual requested URI (correct for template expansions).
    this.resource(forwardedConfig, (params?: Record<string, string>) => {
      const ctx = contextStore.getStore()!
      return child._dispatchResource(originalUri, params, ctx).then((result) =>
        prefix && resource.skillOwner && result instanceof ResourceResult
          ? new ResourceResult(result.contents.map((content) => ({ ...content, uri: prefixResourceUri(content.uri, prefix) })))
          : result)
    })
    getMirrored()!.mountedFrom = child
    if (resource.skillOwner) this._markSkillResourceOwner(targetUri, resource.skillOwner)
  }

  private _mirrorPrompt(child: FastMCP, prompt: RegisteredPrompt, prefix?: string): void {
    const originalName = prompt.config.name
    const key = prefix ? `${prefix}_${originalName}` : originalName
    const existing = this._prompts.get(key)
    if (existing && existing.mountedFrom !== child) throw new Error(`Prompt name collision on mount: "${key}" is already registered`)
    const forwardedConfig = { ...prompt.config, name: key }
    const handler = (args?: Record<string, string>) => {
      const ctx = contextStore.getStore()!
      // LOAD-BEARING for the stateless inputRequests guard, same reasoning as _mirrorTool's
      // matching comment above: wrapping an InputRequiredResult here would skip the parent's
      // top-level convertPromptResult -> assertInputRequestsAllowedStateless (mrtr.ts) check,
      // silently handing a stateless legacy client an unusable inputRequests result.
      return child._dispatchPrompt(originalName, args ?? {}, ctx).then((result) =>
        isInputRequiredResult(result) ? result : new PromptResult(result.messages, result.description),
      )
    }
    this._registerPrompt({ config: forwardedConfig, handler, mountedFrom: child })
  }

  private _mountSkills(child: FastMCP, prefix?: string): void {
    if (this._mountedSkillChildren.has(child)) return
    this._mountedSkillChildren.add(child)
    this._addSkillSource(async (ctx, uri) => {
      const originalUri = uri && prefix ? uri.replace(`://${prefix}/`, '://') : uri
      const visible = new Set((await child._visibleSkills(ctx, originalUri)).map((entry) => entry.uri))
      const sources = await child._skillRegistry.load(ctx, originalUri)
      return sources.map((source) => {
        const rewrite = (uri: string) => prefix ? prefixResourceUri(uri, prefix) : uri
        const entry = { ...source.entry, uri: rewrite(source.entry.uri),
          resources: source.entry.resources === 'dynamic' ? 'dynamic' as const : source.entry.resources.map((file) => ({ ...file, uri: rewrite(file.uri) })) }
        return {
          entry,
          owner: source.owner,
          discoverable: visible.has(source.entry.uri),
          async checkAccess(uri: string) {
            const targetPrefix = entry.uri.slice(0, -'SKILL.md'.length)
            const originalPrefix = source.entry.uri.slice(0, -'SKILL.md'.length)
            const original = uri.startsWith(targetPrefix) ? originalPrefix + uri.slice(targetPrefix.length) : undefined
            const resolved = original ? child._resolveResource(original)?.resource : undefined
            if (!original || !resolved || resolved.config.disabled || (resolved.handler !== child._skillResourceHandler && (!source.owner || resolved.skillOwner !== source.owner))) throw new AuthorizationError('Skill file is unavailable on the child server')
            await child._skillRegistry.authorize(source, ctx, original)
            for (const mw of child._middleware) await mw.checkResourceAccess?.(original, ctx)
          },
          async read(uri: string) {
            const original = source.entry.resources === 'dynamic' ? undefined : source.entry.resources.find((file) => rewrite(file.uri) === uri)?.uri
            if (!original) throw new ResourceNotFoundError(uri)
            for (const mw of child._middleware) await mw.checkResourceAccess?.(original, ctx)
            const result = await contextStore.run(ctx, () => runMiddlewareChain(child._middleware, 'resources/read', { uri: original }, ctx,
              () => child._skillRegistry.read(original, ctx)))
            const content = result.contents[0]
            if (result.contents.length !== 1 || content.uri !== original) throw new Error(`Invalid mounted skill resource: ${original}`)
            if (content.text !== undefined) return new TextEncoder().encode(content.text)
            if (content.blob !== undefined) return new Uint8Array(Buffer.from(content.blob, 'base64'))
            throw new Error(`Empty mounted skill resource: ${original}`)
          },
        }
      })
    })
  }

  /** Mount a child server onto this server. All tools, resources, and prompts from the child become accessible via this server. Pass a prefix to namespace names and prevent collisions. */
  mount(child: FastMCP, prefix?: string): this {
    if (child === this) throw new Error('Cannot mount a server onto itself')
    if (this._mountedChildren.has(child)) return this
    this._mountedChildren.add(child)
    if (child._skillRegistry.enabled) this._mountSkills(child, prefix)
    child._skillsRegisteredCallbacks.push(() => this._mountSkills(child, prefix))
    child._skillOwnerUpdatedCallbacks.push((uri, owner) => this._markSkillResourceOwner(prefix ? prefixResourceUri(uri, prefix) : uri, owner))

    for (const tool of child._tools.values()) this._mirrorTool(child, tool, prefix)
    for (const resource of child._staticResources.values()) this._mirrorResource(child, resource, prefix)
    for (const resource of child._templateResources.values()) this._mirrorResource(child, resource, prefix)
    for (const prompt of child._prompts.values()) this._mirrorPrompt(child, prompt, prefix)

    child._toolRegisteredCallbacks.push((tool) => this._mirrorTool(child, tool, prefix))
    child._resourceRegisteredCallbacks.push((resource) => this._mirrorResource(child, resource, prefix))
    child._promptRegisteredCallbacks.push((prompt) => this._mirrorPrompt(child, prompt, prefix))

    child._toolRemovedCallbacks.push((name) => {
      const key = prefix ? `${prefix}_${name}` : name
      if (this._tools.get(key)?.mountedFrom === child) this._removeTool(key)
    })
    child._resourceRemovedCallbacks.push((uri) => {
      const key = prefix ? prefixResourceUri(uri, prefix) : uri
      const mirrored = this._staticResources.get(key) ?? this._templateResources.get(key)
      if (mirrored?.mountedFrom === child) this._removeResource(key)
    })
    child._promptRemovedCallbacks.push((name) => {
      const key = prefix ? `${prefix}_${name}` : name
      if (this._prompts.get(key)?.mountedFrom === child) this._removePrompt(key)
    })

    // When this server closes, drain the child's owned proxy connections
    this._proxyCloseCallbacks.push(async () => {
      await Promise.all(child._proxyCloseCallbacks.map((cb) => cb().catch(() => {})))
      child._proxyCloseCallbacks.length = 0
    })

    return this
  }

  /** Register a callback invoked when this server is closed — used by proxy connections. */
  _addCloseCallback(cb: () => Promise<void>): void {
    this._proxyCloseCallbacks.push(cb)
  }

  /**
   * Register a provider (FastMCPApp or FastMCP) on this server.
   * All tools, resources, and prompts from the provider are mounted without a prefix.
   * For FastMCPApp, pass provider.server; for FastMCP, pass directly.
   */
  addProvider(provider: FastMCP | { server: FastMCP }): this {
    const child = 'server' in provider ? provider.server : provider
    return this.mount(child)
  }

  private _applyTransformsToTools(
    tools: RegisteredTool[],
  ): Array<{ name: string; title: string | undefined; description: string; originalName: string; config: ToolConfig; handler: (args: unknown) => unknown }> {
    return tools.flatMap((tool) => {
      const view = applyTransformChain<ToolView>(
        { name: tool.config.name, title: tool.config.title, description: tool.config.description, tags: tool.config.tags ?? [] },
        this._transforms,
        (t, v) => t.transformTool?.(v),
      )
      return view
        ? [{ name: view.name, title: view.title, description: view.description, originalName: tool.config.name, config: tool.config, handler: tool.handler }]
        : []
    })
  }

  private _applyTransformsToResources(
    resources: RegisteredResource[],
  ): Array<{ uri: string; name: string; originalUri: string; config: ResourceConfig; handler: (params?: Record<string, string>) => unknown }> {
    return resources.flatMap((r) => {
      const resolvedName = r.config.name ?? r.config.uri
      const view = applyTransformChain<ResourceView>(
        { uri: r.config.uri, name: resolvedName, tags: r.config.tags ?? [], mimeType: r.config.mimeType, title: r.config.title },
        this._transforms,
        (t, v) => t.transformResource?.(v),
      )
      return view
        ? [{ uri: view.uri, name: view.name, originalUri: r.config.uri, config: r.config, handler: r.handler }]
        : []
    })
  }

  private _applyTransformsToResourceTemplates(
    templates: RegisteredResource[],
  ): Array<{ uri: string; name: string; originalUri: string; config: ResourceConfig; handler: (params?: Record<string, string>) => unknown }> {
    return templates.flatMap((r) => {
      const resolvedName = r.config.name ?? r.config.uri
      const view = applyTransformChain<ResourceView>(
        { uri: r.config.uri, name: resolvedName, tags: r.config.tags ?? [], mimeType: r.config.mimeType, title: r.config.title },
        this._transforms,
        (t, v) => t.transformResourceTemplate?.(v),
      )
      return view
        ? [{ uri: view.uri, name: view.name, originalUri: r.config.uri, config: r.config, handler: r.handler }]
        : []
    })
  }

  private _applyTransformsToPrompts(
    prompts: RegisteredPrompt[],
  ): Array<{ name: string; description: string; originalName: string; config: ResolvedPromptConfig; handler: (args?: Record<string, string>) => unknown }> {
    return prompts.flatMap((p) => {
      const view = applyTransformChain<PromptView>(
        { name: p.config.name, description: p.config.description, tags: p.config.tags ?? [] },
        this._transforms,
        (t, v) => t.transformPrompt?.(v),
      )
      return view
        ? [{ name: view.name, description: view.description, originalName: p.config.name, config: p.config, handler: p.handler }]
        : []
    })
  }

  private _buildSynthesizedTools(resourceViews: ResourceView[], promptViews: PromptView[]): SynthesizedTool[] {
    if (this._transforms.length === 0) return []
    const raw = this._transforms.flatMap((t) => t.synthesizeTools?.(resourceViews, promptViews) ?? [])
    return raw.flatMap((s) => {
      const view = applyTransformChain<ToolView>(
        { name: s.name, title: s.title, description: s.description, tags: [] },
        this._transforms,
        (t, v) => t.transformTool?.(v),
      )
      return view ? [{ ...s, name: view.name, title: view.title, description: view.description }] : []
    })
  }

  private async _getVisibleViews(
    token: AccessToken | undefined,
  ): Promise<{ resourceViews: ResourceView[]; promptViews: PromptView[] }> {
    const visibleStatic = (
      await Promise.all(
        [...this._staticResources.values()].map(async (r) => {
          if (r.config.disabled) return null
          if (!r.config.auth) return r
          if (!token) return null
          try { await r.config.auth(token); return r } catch { return null }
        }),
      )
    ).filter((r): r is RegisteredResource => r !== null)

    const visibleTemplates = (
      await Promise.all(
        [...this._templateResources.values()].map(async (r) => {
          if (r.config.disabled) return null
          if (!r.config.auth) return r
          if (!token) return null
          try { await r.config.auth(token); return r } catch { return null }
        }),
      )
    ).filter((r): r is RegisteredResource => r !== null)

    const visiblePrompts = (
      await Promise.all(
        [...this._prompts.values()].map(async (p) => {
          if (p.config.disabled) return null
          if (!p.config.auth) return p
          if (!token) return null
          try { await p.config.auth(token); return p } catch { return null }
        }),
      )
    ).filter((p): p is RegisteredPrompt => p !== null)

    const resourceViews: ResourceView[] = [
      ...this._applyTransformsToResources(visibleStatic),
      ...this._applyTransformsToResourceTemplates(visibleTemplates),
    ].map((r) => ({
      uri: r.uri,
      name: r.name,
      tags: r.config.tags ?? [],
      mimeType: r.config.mimeType,
      title: r.config.title,
    }))

    const promptViews: PromptView[] = this._applyTransformsToPrompts(visiblePrompts).map((p) => ({
      name: p.name,
      description: p.description,
      tags: p.config.tags ?? [],
    }))

    return { resourceViews, promptViews }
  }

  /**
   * Add a middleware to the pipeline.
   *
   * Can be called at any point before the first request arrives. `setup()` is
   * called immediately on the primary server so that notification handlers and
   * other server-level side-effects are active before `connect()` / `run()` is
   * called. HTTP sessions created after `use()` will also have `setup()` called
   * via `_makeServer()`.
   */
  use(mw: Middleware): this {
    this._middleware.push(mw)
    if (mw instanceof LoggingMiddleware) mw._bindLogger(this._logger)
    mw.setup?.(this._primaryServer)
    return this
  }

  /**
   * Serve an MCP protocol extension from this server, such as `EventsExtension`.
   *
   * Takes any `ServerExtension` built for the MCP TypeScript SDK. The extension's request
   * methods run through this server's middleware, and `getContext()` works inside them.
   * Its `setup()` runs once per connection or stateless request, and must be synchronous.
   * It gets `ctx.mcp.server`; register tools, resources and prompts on this server instead
   * of through `ctx.mcp`. Add extensions before starting the server. Mounting a server does
   * not carry its extensions over to the parent.
   *
   * @experimental Extensions may change in a minor release while their specifications settle.
   */
  addExtension(extension: ServerExtension): this {
    const { id } = extension
    if (this._isRunning) throw new Error(`Add extension "${id}" before starting the server.`)
    if (id === UI_EXTENSION_KEY || id === SKILLS_EXTENSION_ID || id === TASKS_EXTENSION_ID) throw new Error(`FastMCP already serves "${id}" itself.`)
    if (this._extensions.some((other) => other.id === id)) throw new Error(`Extension "${id}" is already added.`)
    this._extensions.push(extension)
    try {
      // Runs setup() now, so a broken extension fails here and not on the first request.
      this._primaryServer = this._makeServer()
    } catch (error) {
      this._extensions.pop()
      throw error
    }
    return this
  }

  getContext(): McpContext {
    const ctx = contextStore.getStore()
    if (!ctx) throw new Error('getContext() called outside of a request handler')
    return ctx
  }

  /** The bound address after run() resolves for the http transport. Null for stdio or before run(). */
  get address(): ServerAddress | null {
    return this._address
  }

  /**
   * Whether `run()` or `connect()` has been called on this instance. Used by the
   * CLI's entrypoint loader to detect servers that already started themselves via
   * top-level code, so it doesn't attempt to start them a second time.
   */
  get isRunning(): boolean {
    return this._isRunning
  }

  async connect(transport: Transport): Promise<void> {
    this._isRunning = true
    // Rebuild so UI extension capability reflects all registered components.
    this._primaryServer = this._makeServer()
    await this._primaryServer.connect(transport)
  }

  /**
   * Serve an MCP request through a web-standard, fetch-native HTTP entrypoint.
   *
   * This entrypoint is always stateless and does not require `run()`: legacy
   * (2025-era) requests use a fresh server instance per request, while modern
   * (2026-07-28) requests share the instance's modern handler and event bus.
   * Authentication is deliberately external — `options.authInfo` is trusted and
   * passed unchanged into the protocol handler, where it is exposed as `ctx.auth`.
   * The embedding framework also owns Host/Origin validation and should abort its
   * carrying requests during shutdown; stateless legacy response streams follow
   * that request lifecycle, while `close()` terminates modern exchanges and streams.
   */
  async fetch(request: Request, options?: McpHandlerRequestOptions): Promise<Response> {
    if (request.method.toUpperCase() === 'POST' && !isJsonContentType(request.headers.get('content-type'))) {
      return new Response(
        JSON.stringify({ error: 'Unsupported Media Type: expected application/json' }),
        { status: 415, headers: { 'Content-Type': 'application/json' } },
      )
    }

    const legacy = await isLegacyRequest(request, options?.parsedBody)
    if (legacy) return this._getStatelessLegacyHandler()(request, options)
    return this._getModernHandler().fetch(request, options)
  }

  /**
   * Modern-era (2026-07-28) in-process fetch entrypoint — the `McpServerLike`
   * duck-type hook `fastmcp-ts/client`'s `Client` looks for when a caller pins
   * modern era for an in-process server (`versionNegotiation: { mode: { pin:
   * '2026-07-28' } } }`). Delegates directly to the same `createMcpHandler`
   * instance the real HTTP modern path uses (`_getModernHandler`), so this is
   * the identical dispatch a real network connection would get — no sockets,
   * same code. Modern-only (`legacy: 'reject'`): a client using `'auto'` or
   * `'legacy'` negotiation instead goes through `connect()` + `InMemoryTransport`
   * (2025-era only), unaffected by this method.
   */
  async _modernFetch(request: Request, options?: McpHandlerRequestOptions): Promise<Response> {
    return this._getModernHandler().fetch(request, options)
  }

  async run(options?: RunOptions): Promise<void> {
    this._isRunning = true
    const rawTransport = process.env.MCP_TRANSPORT ?? options?.transport ?? 'stdio'
    if (rawTransport !== 'stdio' && rawTransport !== 'http') {
      throw new Error(`Unknown transport: "${rawTransport}". Supported: stdio, http.`)
    }
    const transport = rawTransport as 'stdio' | 'http'

    const port = options?.port ?? parseInt(process.env.MCP_PORT ?? process.env.PORT ?? '3000', 10)
    const host = options?.host ?? process.env.MCP_HOST ?? '127.0.0.1'
    const path = options?.path ?? process.env.MCP_PATH ?? '/mcp'

    // Resolved for every transport so a malformed value fails loudly at startup
    // regardless of how the server is being served. Only the http path reads it.
    this._stateless = options?.stateless ?? envBool('FASTMCP_STATELESS_HTTP') ?? false

    // Resolved for every transport so a malformed value fails loudly at startup
    // (the `stateless` precedent). Only the http branch registers the route.
    const resolvedHealth = resolveHealth(options?.health)

    if (transport === 'stdio') {
      this._logger.startupBanner({ name: this.name, version: this.version, transport: 'stdio' })
      const { StdioServerTransport, serveStdio } = await import('@modelcontextprotocol/server/stdio')
      const stdioTransport = new StdioServerTransport(options?.stdin, options?.stdout)
      // serveStdio owns the connection's era decision (from the opening exchange) and
      // pins one instance from the factory for the connection's lifetime — unlike
      // connect(), which is always 2025-era (used by in-process/test transports).
      // The factory may be invoked twice (a discarded server/discover probe instance,
      // then the real pinned one); _stdioServer always ends up holding the latter.
      // The factory receives `ctx.era` because serveStdio always classifies the
      // opening exchange's era before constructing an instance for it (including
      // the discarded probe instance, which is itself a modern-era construction).
      // `_stdioModern` records that decision for notifyResourceUpdated's fan-out:
      // a modern stdio connection delivers through the SDK's listen router (which
      // filters by the honored subscription set), not the legacy per-session push.
      this._stdioHandle = serveStdio(
        (ctx) => {
          // Capture the state Map so the resource-updated fan-out can reach this
          // connection's per-session subscription set (see _notifyResourceUpdated).
          const stdioState = new Map<string, unknown>()
          this._stdioState = stdioState
          this._stdioModern = ctx.era === 'modern'
          this._stdioServer = this._makeServer(stdioState)
          return this._stdioServer
        },
        { transport: stdioTransport },
      )
    } else {
      if (resolvedHealth) {
        this._customRoutes.register(
          { path: resolvedHealth.path },
          () =>
            // An empty body maps to a null Response body (no Content-Type either): the
            // fetch spec forbids any body, even '', on 101/204/205/304, and resolveHealth
            // already rejected a non-empty body on those statuses — so branching on the
            // body alone is enough to keep this call from throwing.
            resolvedHealth.body === ''
              ? new Response(null, { status: resolvedHealth.status })
              : new Response(resolvedHealth.body, {
                  status: resolvedHealth.status,
                  headers: { 'Content-Type': 'text/plain' },
                }),
        )
      }
      const protectedResource = this._oauth ? undefined : getProtectedResource(this._auth)
      let challenge: BearerChallengeConfig | undefined
      if (protectedResource) {
        const route = protectedResourceRoute(protectedResource, path)
        // A custom route dispatches before auth, so clients can read the
        // document without a token.
        this._customRoutes.register({ path: route.path }, (request) =>
          Response.json(route.metadata, {
            headers: this._cors
              ? corsResponseHeaders(this._cors, request.headers.get('origin') ?? undefined, this._logger)
              : {},
          }),
        )
        this._protectedResourceRoutePath = route.path
        challenge = { resourceMetadataUrl: route.metadataUrl, scopes: protectedResource.scopesSupported }
      }
      try {
        this._customRoutes.assertNoMcpCollision(path)
        if (this._oauth) {
          await this._runHttpOAuth(port, host, path)
        } else {
          await this._runHttpSimple(port, host, path, challenge)
        }
      } catch (err) {
        // Remove the metadata route so a retry (for example after EADDRINUSE)
        // does not fail on a duplicate path.
        this._unregisterProtectedResourceRoute()
        throw err
      }
    }
  }

  /** Lazily builds the modern (2026-07-28) HTTP handler. One per FastMCP instance;
   * builds a fresh Server (via _makeServer) per request, matching createMcpHandler's
   * per-request-factory model. Modern-only (legacy: 'reject') — legacy (2025-era)
   * traffic is routed separately: to the existing sessionful transport by
   * _dispatchHttp, or to the stateless fallback by fetch(). This preserves the
   * session state and server-initiated-request shim for run()'s default HTTP path. */
  private _getModernHandler(): McpHttpHandler {
    if (!this._modernHandler) {
      this._modernHandler = createMcpHandler(() => this._makeServer(new Map()), {
        legacy: 'reject',
        ...(this._eventBus ? { bus: this._eventBus } : {}),
      })
    }
    return this._modernHandler
  }

  /** Lazily builds the stateless legacy (2025-era) HTTP handler. One per FastMCP
   * instance, mirroring _getModernHandler's per-instance, per-request-factory model.
   *
   * The SDK serves each POST from a fresh instance of the factory over a transport
   * built with `sessionIdGenerator: undefined`, and answers GET and DELETE with 405
   * because both are session operations that mean nothing per request.
   *
   * Used unconditionally by fetch(), and by run() only when `_stateless` is on.
   * The sessionful transport in _dispatchLegacyHttp is untouched and remains the
   * default for listener-based HTTP deployments. */
  private _getStatelessLegacyHandler(): LegacyHttpHandler {
    if (!this._statelessLegacyHandler) {
      this._statelessLegacyHandler = legacyStatelessFallback(
        () => this._makeServer(new Map(), { stateless: true }),
        (error) => this._logger.error('stateless legacy serving failed', { component: 'http', error }),
      )
    }
    return this._statelessLegacyHandler
  }

  /**
   * Dual-era HTTP dispatch shared by the OAuth and non-OAuth serve paths. Assumes CORS
   * and auth have already been handled by the caller (req.auth already set, if any —
   * both the legacy transport and the modern handler read it as pass-through authInfo).
   */
  private async _dispatchHttp(req: IncomingMessage, res: ServerResponse): Promise<void> {
    // DNS-rebinding protection runs first and is header-only, so it never reads the
    // request body — no contention with the body parsing the legacy/modern branches do
    // below. Each guard writes the SDK's 403 JSON-RPC rejection and returns false when it
    // rejects, covering BOTH the legacy sessionful transport and the modern
    // createMcpHandler path from this one shared choke point.
    if (this._hostGuard && !this._hostGuard(req, res)) return
    if (this._originGuard && !this._originGuard(req, res)) return

    const { toNodeHandler, toWebRequest } = await import('@modelcontextprotocol/node')

    // Drains the raw Node req stream and builds a web-standard Request from the
    // buffered bytes; req cannot be re-read as a stream after this.
    const request = await toWebRequest(req)

    if (req.method === 'POST' && !isJsonContentType(request.headers.get('content-type'))) {
      res
        .writeHead(415, { 'Content-Type': 'application/json' })
        .end(JSON.stringify({ error: 'Unsupported Media Type: expected application/json' }))
      return
    }

    // No parsedBody passed here, so isLegacyRequest reads from an internal clone —
    // `request` itself stays fully unread, so we can still read its body below.
    const legacy = await isLegacyRequest(request)

    const parsedBody = req.method === 'POST' ? await request.json().catch(() => undefined) : undefined

    // close() already ended the open streams. A client that reconnects at once, as an
    // event subscriber does, would open one that nothing ends, and close() would never return.
    if (this._isClosing) {
      res
        .writeHead(503, { 'Content-Type': 'application/json', Connection: 'close' })
        .end(JSON.stringify({ error: 'Server is shutting down' }))
      return
    }

    if (legacy) {
      // Stateless serves 2025-era traffic per request through the SDK's own
      // stateless leg, so consecutive requests may land on different instances.
      // Sessionful serving is the default and keeps the in-memory session map.
      if (this._stateless) {
        // toNodeHandler wants a `{ fetch }`-shaped handler (FetchLikeMcpHandler);
        // LegacyHttpHandler is the bare fetch-shaped function itself, so wrap it
        // rather than widening toNodeHandler's own parameter type.
        await toNodeHandler({ fetch: this._getStatelessLegacyHandler() })(req, res, parsedBody)
      } else {
        await this._dispatchLegacyHttp(req, res, parsedBody)
      }
    } else {
      await toNodeHandler(this._getModernHandler())(req, res, parsedBody)
    }
  }

  /** Existing sessionful Streamable HTTP handling for 2025-era clients — unchanged
   * behavior from before the dual-era split, just shared between the OAuth and
   * non-OAuth serve paths instead of duplicated. */
  private async _dispatchLegacyHttp(
    req: IncomingMessage,
    res: ServerResponse,
    parsedBody: unknown,
  ): Promise<void> {
    const { NodeStreamableHTTPServerTransport } = await import('@modelcontextprotocol/node')
    const sessionId = req.headers['mcp-session-id'] as string | undefined
    let mcpTransport: NodeStreamableHTTPServerTransport

    if (sessionId) {
      const existing = this._sessions.get(sessionId)
      if (!existing) {
        res.writeHead(404, { 'Content-Type': 'application/json' }).end(JSON.stringify({ error: 'Session not found' }))
        return
      }
      mcpTransport = existing.transport
    } else {
      const sessionState = new Map<string, unknown>()
      const sessionServer = this._makeServer(sessionState)
      mcpTransport = new NodeStreamableHTTPServerTransport({
        sessionIdGenerator: () => randomUUID(),
        // SEP-1699 SSE resumability: a bounded per-session event store makes the
        // transport prime each 2025-11-25+ POST SSE stream with an `id`+empty-`data`
        // event (a Last-Event-ID resume anchor) and a `retry` hint, and lets a client
        // replay missed events after reconnecting. Retention is bounded (see
        // BoundedEventStore); the store is discarded with the session on close.
        eventStore: new BoundedEventStore(),
        retryInterval: LEGACY_SSE_RETRY_MS,
        onsessioninitialized: (id) => {
          this._sessions.set(id, { transport: mcpTransport, server: sessionServer, state: sessionState })
          this._logger.debug('session opened', { component: 'http', sessionId: id })
        },
        onsessionclosed: (id) => {
          const session = this._sessions.get(id)
          if (session) {
            const callbacks = (session.state.get(SESSION_CLOSE_CALLBACKS_KEY) as Array<() => void> | undefined) ?? []
            for (const cb of callbacks) cb()
          }
          this._sessions.delete(id)
          this._logger.debug('session closed', { component: 'http', sessionId: id })
        },
      })
      await sessionServer.connect(mcpTransport)
    }

    await mcpTransport.handleRequest(req, res, parsedBody)
  }

  /**
   * Resolve the DNS-rebinding Host/Origin guards for this serve from
   * `FastMCPOptions.dnsRebinding` and the bind `host`. Sets `_hostGuard` / `_originGuard`
   * (null = protection off). See the `dnsRebinding` option doc for the default posture.
   */
  private _resolveDnsRebindingGuards(host: string): void {
    const opt = this._dnsRebindingOptions
    // No config at all + a routable bind = open by default. Warn once so the operator
    // knows the posture; an explicit dnsRebinding (any shape) means they chose it.
    if (opt === undefined && !isLoopbackHost(host) && !_dnsRebindingWarned) {
      _dnsRebindingWarned = true
      this._logger.warn(
        'This HTTP server accepts requests from any Host or Origin. ' +
          'Set dnsRebinding in FastMCPOptions to protect local deployments against DNS rebinding.',
        { component: 'http' },
      )
    }
    const hasExplicitAllowlist = opt?.allowedHosts !== undefined || opt?.allowedOrigins !== undefined
    // Explicit `enabled` wins; otherwise supplying an allowlist, or binding a loopback
    // host, turns protection on. A routable bind with no config stays off (see option doc).
    const enabled = opt?.enabled ?? (hasExplicitAllowlist || isLoopbackHost(host))
    if (!enabled) {
      this._hostGuard = null
      this._originGuard = null
      return
    }
    this._hostGuard = hostHeaderValidation(opt?.allowedHosts ?? localhostAllowedHostnames())
    this._originGuard = originValidation(opt?.allowedOrigins ?? localhostAllowedOrigins())
  }

  private async _runHttpOAuth(port: number, host: string, path: string): Promise<void> {
    this._resolveDnsRebindingGuards(host)
    const express = (await import('express')).default
    const { mcpAuthRouter } = await import('@modelcontextprotocol/server-legacy/auth')
    const { requireBearerAuth } = await import(
      '@modelcontextprotocol/server-legacy/auth'
    )

    const oauth = this._oauth!
    const app = express()

    // Global CORS preflight + MCP-endpoint headers, mirroring _runHttpSimple:
    // preflight answers before custom routes and auth; response headers attach
    // before requireBearerAuth so a browser can read the 401 challenge.
    // mcpAuthRouter's own endpoints (authorize/token/register/metadata) manage
    // their own headers and are left untouched.
    if (this._cors) {
      const cors = this._cors
      app.use((req, res, next) => {
        if (req.method === 'OPTIONS') {
          res.writeHead(204, corsPreflightHeaders(cors, req.headers.origin, this._logger)).end()
          return
        }
        if (req.path === path) {
          for (const [k, v] of Object.entries(corsResponseHeaders(cors, req.headers.origin, this._logger))) res.setHeader(k, v)
        }
        next()
      })
    }

    // One registry-driven middleware, registered ahead of the OAuth router and the
    // bearer-gated MCP endpoint, so it dispatches custom routes first: no auth in
    // front of a route handler. Matching goes through the registry's match(), the
    // same exact-path lookup the simple serve path uses, not express's app.all
    // pattern matching: app.all runs paths through path-to-regexp, which is
    // case-insensitive, non-strict on trailing slashes, and treats characters like
    // : and * as pattern syntax. That let a registered route answer requests it was
    // never meant to (for example a route on /MCP shadowing POST /mcp, bypassing
    // assertNoMcpCollision's case-sensitive check). match() returns null for OPTIONS,
    // so it falls through via next(): with CORS enabled the preflight middleware
    // above already answered OPTIONS 204; with `http.cors: false` express answers
    // with its own 404-style response, same as for the MCP endpoint here.
    app.use((req, res, next) => {
      const match = this._customRoutes.match(req.path, req.method ?? '')
      if (!match) return next()
      if (match.kind === 'method-mismatch') return writeMethodNotAllowed(res, match.allow)
      void serveCustomRouteNode(match.handler, req, res, this._logger)
    })

    // Bind first so we can infer the issuerUrl from the actual bound port (handles port=0)
    const httpServer = await new Promise<HttpServer>((resolve, reject) => {
      const srv = app.listen(port, host, () => resolve(srv))
      srv.on('error', reject)
    })

    const bound = httpServer.address() as AddressInfo
    const issuerUrl = oauth.issuerUrl ?? new URL(`http://${bound.address}:${bound.port}`)

    // Explicit URLs keep the metadata path-scoped independent of the SDK's defaults (typescript-sdk#2751).
    const resourceServerUrl = new URL(path, issuerUrl)
    const resourceMetadataUrl = getOAuthProtectedResourceMetadataUrl(resourceServerUrl)

    // OAuth endpoints (authorize, token, register, metadata)
    app.use(
      mcpAuthRouter({
        provider: oauth.provider,
        issuerUrl,
        resourceServerUrl,
        scopesSupported: oauth.scopes,
      }),
    )

    // MCP endpoint — protected by bearer auth; requireBearerAuth sets req.auth, which
    // both the legacy transport and the modern handler read as pass-through authInfo.
    app.all(
      path,
      requireBearerAuth({ verifier: oauth.provider, resourceMetadataUrl }),
      async (req, res) => {
        await this._dispatchHttp(req, res)
      },
    )

    this._httpServer = httpServer
    this._trackResponses(httpServer)
    this._address = { host: bound.address, port: bound.port, path }
    const url = `http://${bound.address}:${bound.port}${path}`
    this._logger.startupBanner({ name: this.name, version: this.version, transport: 'http', url })
    this._logger.listening(url)
  }

  private async _runHttpSimple(
    port: number,
    host: string,
    path: string,
    challenge?: BearerChallengeConfig,
  ): Promise<void> {
    this._resolveDnsRebindingGuards(host)
    const { createServer } = await import('node:http')

    const auth = this._auth
    const cors = this._cors

    const httpServer = createServer(async (req, res) => {
      // CORS preflight — answered before custom routes, auth, and the
      // DNS-rebinding guards, exactly as before. Skipped entirely when
      // `http.cors` is `false`; OPTIONS then falls through like any method.
      if (req.method === 'OPTIONS' && cors) {
        res.writeHead(204, corsPreflightHeaders(cors, req.headers.origin, this._logger)).end()
        return
      }

      // Custom routes dispatch before the MCP path check, CORS injection, auth,
      // and the DNS-rebinding guards: a matched handler owns the whole exchange
      // (spec: docs/superpowers/specs/2026-08-10-health-endpoint-custom-routes-design.md).
      const pathname = req.url?.split('?')[0] ?? ''
      const routeMatch = this._customRoutes.match(pathname, req.method ?? '')
      if (routeMatch) {
        if (routeMatch.kind === 'method-mismatch') writeMethodNotAllowed(res, routeMatch.allow)
        else await serveCustomRouteNode(routeMatch.handler, req, res, this._logger)
        return
      }

      if (pathname !== path) {
        res.writeHead(404).end()
        return
      }

      // Attach CORS headers to all MCP-path responses, before auth runs, so
      // a browser can read 401/403 challenges cross-origin.
      if (cors) {
        for (const [k, v] of Object.entries(corsResponseHeaders(cors, req.headers.origin, this._logger))) res.setHeader(k, v)
      }

      // Auth middleware
      if (auth) {
        if (isRequestVerifier(auth)) {
          let accessToken: AccessToken
          try {
            accessToken = await auth.verifyRequest(nodeRequestToHttpContext(req))
          } catch (err) {
            writeVerifierError(res, err, challenge ? bearerChallenge(challenge) : undefined)
            return
          }
          if (!accessToken.token) {
            // Operator bug, not a client error: an empty token would collapse
            // every header-authenticated caller into one response-cache
            // partition (see CachingMiddleware's auth partitioning).
            this._logger.error(
              'RequestVerifier.verifyRequest must set AccessToken.token to a stable, non-empty per-identity value. It keys response-cache partitioning and downstream identity.',
              { component: 'auth' },
            )
            res
              .writeHead(500, { 'Content-Type': 'application/json' })
              .end(JSON.stringify({ error: 'verifyRequest returned an AccessToken with an empty token' }))
            return
          }
          ;(req as IncomingMessage & { auth: AuthInfo }).auth = {
            token: accessToken.token,
            clientId: accessToken.clientId ?? '',
            scopes: accessToken.scopes,
            expiresAt: accessToken.expiresAt,
            extra: accessToken.claims,
          }
        } else {
          const authHeader = req.headers.authorization
          const bearer = authHeader?.startsWith('Bearer ') ? authHeader.slice(7) : null

          if (!bearer) {
            res
              .writeHead(401, {
                'Content-Type': 'application/json',
                'WWW-Authenticate': challenge ? bearerChallenge(challenge) : 'Bearer realm="mcp"',
              })
              .end(JSON.stringify({ error: 'Missing bearer token' }))
            return
          }

          try {
            const accessToken = await auth.verify(bearer)
            ;(req as IncomingMessage & { auth: AuthInfo }).auth = {
              token: accessToken.token,
              clientId: accessToken.clientId ?? '',
              scopes: accessToken.scopes,
              expiresAt: accessToken.expiresAt,
              extra: accessToken.claims,
            }
          } catch (err) {
            writeVerifierError(res, err, challenge ? bearerChallenge(challenge, 'invalid_token') : 'Bearer realm="mcp", error="invalid_token"')
            return
          }
        }
      }

      // NOTE: toNodeHandler-style dispatch writes SDK headers via res.writeHead, which
      // takes precedence over the CORS setHeader calls above if a future SDK release
      // ever emits its own CORS headers on MCP responses. Today it emits none here.
      await this._dispatchHttp(req, res)
    })

    this._httpServer = httpServer
    this._trackResponses(httpServer)

    await new Promise<void>((resolve, reject) => {
      httpServer.once('error', reject)
      httpServer.listen(port, host, resolve)
    })

    const bound = httpServer.address() as AddressInfo
    this._address = { host: bound.address, port: bound.port, path }
    const url = `http://${bound.address}:${bound.port}${path}`
    this._logger.startupBanner({ name: this.name, version: this.version, transport: 'http', url })
    this._logger.listening(url)
  }

  async close(): Promise<void> {
    this._isClosing = true
    try {
      await this._closeAll()
    } finally {
      this._isClosing = false
    }
  }

  private async _closeAll(): Promise<void> {
    await Promise.all(this._proxyCloseCallbacks.map((cb) => cb().catch(() => {})))
    this._proxyCloseCallbacks.length = 0

    await Promise.all(
      [...this._sessions.values()].map(({ transport }) => transport.close().catch(() => {})),
    )
    this._sessions.clear()

    if (this._modernHandler) {
      await this._modernHandler.close()
      this._modernHandler = null
    }

    // LegacyHttpHandler is a bare fetch-shaped function (no `.close()` to call), but it
    // still gets nulled out here, symmetric with `_modernHandler` above: both are
    // per-instance, lazily-built handlers (see `_getStatelessLegacyHandler`'s doc
    // comment), and leaving this one set after close() would serve a stale handler
    // instance if the server is run() again instead of rebuilding a fresh one.
    this._statelessLegacyHandler = null

    if (this._stdioHandle) {
      await this._stdioHandle.close()
      this._stdioHandle = null
      this._stdioServer = null
      this._stdioState = null
      this._stdioModern = false
    }

    this._unregisterProtectedResourceRoute()
    if (this._httpServer) {
      await new Promise<void>((resolve, reject) => {
        // A connection whose last response we already ended can stay open while
        // the peer is not reading the final bytes (a proxy's idle GET event
        // stream, for one), and server.close() would wait on it forever. Give
        // those a grace period to flush, then drop them. Connections still
        // serving a request are left to finish.
        const flushGrace = setTimeout(() => {
          const busy = new Set<unknown>()
          for (const res of this._openResponses) {
            if (!res.writableEnded) busy.add(res.socket)
          }
          for (const socket of this._openSockets) {
            if (!busy.has(socket)) socket.destroy()
          }
        }, HTTP_CLOSE_FLUSH_GRACE_MS)
        flushGrace.unref()
        this._httpServer!.close((err) => {
          clearTimeout(flushGrace)
          if (err != null) reject(err)
          else resolve()
        })
      })
      this._httpServer = null
      this._openResponses.clear()
      this._openSockets.clear()
    }
    this._address = null
    this._tasks?.close()
    this._tasks = undefined
    await this._primaryServer.close()
  }

  private _registerPrompt(registered: RegisteredPrompt): void {
    this._prompts.set(registered.config.name, registered)
    this._notifyPromptListChanged()
    for (const cb of this._promptRegisteredCallbacks) cb(registered)
  }

  /** @internal */
  _hasPromptHandler(name: string, handler: RegisteredPrompt['handler']): boolean {
    return this._prompts.get(name)?.handler === handler
  }

  private _trackResponses(httpServer: HttpServer): void {
    httpServer.on('request', (_req: IncomingMessage, res: ServerResponse) => {
      this._openResponses.add(res)
      res.once('close', () => this._openResponses.delete(res))
    })
    httpServer.on('connection', (socket: Socket) => {
      this._openSockets.add(socket)
      socket.once('close', () => this._openSockets.delete(socket))
    })
  }

  private _unregisterProtectedResourceRoute(): void {
    if (this._protectedResourceRoutePath) {
      this._customRoutes.unregister(this._protectedResourceRoutePath)
      this._protectedResourceRoutePath = null
    }
  }
}
