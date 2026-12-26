import { ProtocolError, ProtocolErrorCode, type BaseContext, type MessageExtraInfo, type Server, type ServerContext } from '@modelcontextprotocol/server'
import { createHash } from 'node:crypto'
import { sessionlessRequests, type McpContext } from './context'
import type { ResolvedLogger } from './logger'
import { TracedServer, toolErrorResult } from './telemetry'

// ---------------------------------------------------------------------------
// Core types
// ---------------------------------------------------------------------------

export interface MiddlewareContext<T = unknown> {
  readonly method: string
  readonly request: T
  readonly mcpContext: McpContext
}

export type Next<R = unknown> = () => Promise<R>

/**
 * A middleware hook. Either call `next()` and return (optionally transforming) its
 * result, or short-circuit by returning your own result without calling `next()`.
 * The return is typed `Promise<unknown>` because a hook can substitute any result
 * shape for the method it intercepts; the framework resolves the concrete type at
 * the call boundary.
 */
export interface Middleware {
  /** Authorize a resource read; also called before publishing a skill's manifest. */
  checkResourceAccess?(uri: string, context: McpContext): void | Promise<void>

  /** Called once per Server instance. Use to register notification handlers or other server-level setup. */
  setup?(server: Server): void

  // Coarse hook — fires for every request that has no more-specific hook on this instance
  onRequest?(ctx: MiddlewareContext, next: Next): Promise<unknown>

  // Per-method hooks — take precedence over onRequest for their specific method
  onCallTool?(ctx: MiddlewareContext, next: Next): Promise<unknown>
  onListTools?(ctx: MiddlewareContext, next: Next): Promise<unknown>
  onReadResource?(ctx: MiddlewareContext, next: Next): Promise<unknown>
  onListResources?(ctx: MiddlewareContext, next: Next): Promise<unknown>
  onListResourceTemplates?(ctx: MiddlewareContext, next: Next): Promise<unknown>
  onGetPrompt?(ctx: MiddlewareContext, next: Next): Promise<unknown>
  onListPrompts?(ctx: MiddlewareContext, next: Next): Promise<unknown>
}

// ---------------------------------------------------------------------------
// Chain execution
// ---------------------------------------------------------------------------

const METHOD_HOOK_KEY: Partial<Record<string, keyof Middleware>> = {
  'tools/call': 'onCallTool',
  'tools/list': 'onListTools',
  'resources/read': 'onReadResource',
  'resources/list': 'onListResources',
  'resources/templates/list': 'onListResourceTemplates',
  'prompts/get': 'onGetPrompt',
  'prompts/list': 'onListPrompts',
}

// eslint-disable-next-line @typescript-eslint/no-explicit-any
type AnyHookFn = (ctx: MiddlewareContext<any>, next: Next<any>) => Promise<any>

function selectHook(mw: Middleware, method: string): AnyHookFn | null {
  const key = METHOD_HOOK_KEY[method]
  const specific = key ? (mw[key] as AnyHookFn | undefined) : undefined
  if (specific) return specific.bind(mw)
  if (mw.onRequest) return (mw.onRequest as AnyHookFn).bind(mw)
  return null
}

/** Build and execute the middleware chain, calling `handler` at the innermost level. */
export function runMiddlewareChain<R>(
  middleware: Middleware[],
  method: string,
  request: unknown,
  mcpContext: McpContext,
  handler: () => Promise<R>,
): Promise<R> {
  const hooks: AnyHookFn[] = []
  for (const mw of middleware) {
    const hook = selectHook(mw, method)
    if (hook) hooks.push(hook)
  }

  const ctx: MiddlewareContext = { method, request, mcpContext }

  function dispatch(i: number): Promise<R> {
    if (i >= hooks.length) return handler()
    return hooks[i](ctx, () => dispatch(i + 1))
  }

  return dispatch(0)
}

// ---------------------------------------------------------------------------
// Built-in middleware
// ---------------------------------------------------------------------------

/** Logs every request with method, outcome, and elapsed time.
 *
 * Output resolution, in order: an explicit `emit` (unchanged legacy behavior,
 * `[fastmcp]`-prefixed strings); the server's framework logger when attached
 * via FastMCPOptions.middleware or `use()`; a plain stderr write. The default
 * was `console.log` before v-next, which corrupted the stdio protocol stream. */
export class LoggingMiddleware implements Middleware {
  private logger: ResolvedLogger | undefined

  constructor(private readonly emit?: (msg: string) => void) {}

  /** @internal Called by FastMCP when this middleware is attached. */
  _bindLogger(logger: ResolvedLogger): void {
    if (!this.emit) this.logger = logger
  }

  // Three output paths, each shaped for its audience:
  // - explicit `emit`: byte-identical to the pre-logger-injection format
  //   (arrows and the ✗ glyph), since callers may already parse it.
  // - `this.logger` (the LOGGER branch): the spec invariant that injected
  //   loggers receive no symbols — plain text plus structured meta.
  // - stderr fallback (detached from a server): presentation output, like
  //   DefaultSink, so it keeps the arrow/glyph format too.
  private emitRequest(method: string): void {
    if (this.emit) { this.emit(`[fastmcp] → ${method}`) ; return }
    if (this.logger) { this.logger.info(`request ${method}`) ; return }
    process.stderr.write(`[fastmcp] → ${method}\n`)
  }

  private emitResponse(method: string, ms: number): void {
    if (this.emit) { this.emit(`[fastmcp] ← ${method} (${ms}ms)`) ; return }
    if (this.logger) { this.logger.info(`response ${method}`, { ms }) ; return }
    process.stderr.write(`[fastmcp] ← ${method} (${ms}ms)\n`)
  }

  private emitFailure(method: string, ms: number, err: unknown): void {
    const message = err instanceof Error ? err.message : String(err)
    if (this.emit) { this.emit(`[fastmcp] ✗ ${method} (${ms}ms): ${message}`) ; return }
    if (this.logger) { this.logger.warn(`request failed ${method}`, { ms, error: err }) ; return }
    process.stderr.write(`[fastmcp] ✗ ${method} (${ms}ms): ${message}\n`)
  }

  async onRequest(ctx: MiddlewareContext, next: Next): Promise<unknown> {
    const t0 = Date.now()
    this.emitRequest(ctx.method)
    try {
      const result = await next()
      this.emitResponse(ctx.method, Date.now() - t0)
      return result
    } catch (err) {
      this.emitFailure(ctx.method, Date.now() - t0, err)
      throw err
    }
  }
}

/**
 * Custom cache key function. Receives the full middleware context so callers can
 * incorporate auth identity or any other dimension into the key.
 *
 * **The default key already partitions by auth identity — you do not need a `keyFn`
 * for auth safety.** The default is
 * `"method:<auth-partition>:JSON(params)"`, where the auth partition is `anon` for a
 * request with no bearer token and the SHA-256 hash of the bearer token for an
 * authenticated request. So a result computed under one identity is never served under
 * another (anonymous and authenticated included, both directions), and auth-filtered
 * list results (tools, resources, prompts) stay per identity.
 *
 * **A custom `keyFn` REPLACES the default partitioning entirely — you then own it.**
 * The key you return is used verbatim; the auth partition is not merged in. If your
 * cached values depend on the caller identity, include an identity dimension yourself.
 * Use the same dimension the default uses — the bearer token, HASHED. Never place the
 * raw token in a cache key:
 *
 * ```ts
 * import { createHash } from 'node:crypto'
 *
 * new CachingMiddleware(60_000, (ctx) => {
 *   const token = ctx.mcpContext.auth?.token
 *   const id = token ? createHash('sha256').update(token).digest('hex') : 'anon'
 *   return `${ctx.method}:${id}:${JSON.stringify(ctx.request)}`
 * })
 * ```
 *
 * `clientId` is a coarser alternative (`ctx.mcpContext.auth?.clientId`), but two tokens
 * may share a `clientId` yet differ in scope, so a `clientId` key can merge identities
 * that must stay apart. Prefer the hashed token.
 */
export type CacheKeyFn = (ctx: MiddlewareContext) => string

/** TTL-based response cache. The default key is method + auth partition + serialised
 *  request params, so a cached result is served only to the identity that produced it
 *  (anonymous is its own partition; authenticated requests partition by bearer-token
 *  hash). Auth-filtered results (tools/list visibility, resources/read contents,
 *  prompts, completion) therefore never cross identities. Pass a custom `keyFn` to
 *  replace this partitioning — the caller then owns identity partitioning (see
 *  {@link CacheKeyFn}). */
export class CachingMiddleware implements Middleware {
  private readonly _cache = new Map<string, { value: unknown; expiresAt: number }>()

  /**
   * The methods whose result depends only on their params and the caller. Anything else
   * goes to its handler every time: `resources/subscribe` and `unsubscribe` change session
   * state, `skills/*` must match the files on disk, and FastMCP can't know what a method
   * from `addExtension()` does. A cached `events/poll` would hide new events.
   */
  private static readonly _cacheableMethods = new Set<string>([
    'tools/list',
    'tools/call',
    'resources/list',
    'resources/templates/list',
    'resources/read',
    'prompts/list',
    'prompts/get',
    'completion/complete',
  ])

  constructor(
    readonly ttl: number = 60_000,
    private readonly _keyFn?: CacheKeyFn,
  ) {}

  /**
   * Auth partition for the default cache key. A cache entry written under one auth
   * identity must never be served under another, so the identity is folded into the
   * key. Anonymous requests (`mcpContext.auth` undefined — a stdio request without a
   * CLI env token, and every request to a server with no auth configured) share the
   * single `anon` partition, matching the pre-partition default. An authenticated request is
   * partitioned by the SHA-256 hash of its bearer token: the token is the identity
   * credential, so two callers can never collide, and its hash — never the raw token —
   * goes in the key. The bearer token is used rather than `clientId` because two tokens
   * may share a `clientId` yet differ in scope, which must NOT share a partition. A
   * 64-char hex hash can never equal the literal `anon`, so anonymous and authenticated
   * partitions are disjoint in both directions.
   */
  private static _authPartition(ctx: MiddlewareContext): string {
    const token = ctx.mcpContext.auth?.token
    if (token === undefined) return 'anon'
    return createHash('sha256').update(token).digest('hex')
  }

  // A client with a progress handler stamps a fresh `_meta.progressToken` on every
  // request. Leave it out of the default key so identical calls still match.
  private static _withoutProgressToken(request: unknown): unknown {
    if (typeof request !== 'object' || request === null) return request
    const meta = (request as { _meta?: unknown })._meta
    if (typeof meta !== 'object' || meta === null || !('progressToken' in meta)) return request
    const { progressToken: _progressToken, ...rest } = meta as Record<string, unknown>
    return { ...request, _meta: rest }
  }

  async onRequest(ctx: MiddlewareContext, next: Next): Promise<unknown> {
    if (!CachingMiddleware._cacheableMethods.has(ctx.method)) return next()
    if (ctx.method === 'resources/read' && typeof ctx.request === 'object' && ctx.request !== null
      && 'uri' in ctx.request && typeof ctx.request.uri === 'string' && ctx.request.uri.startsWith('skill://')) return next()

    // Multi-round-trip (inputRequired) exclusion. A retry re-sends byte-identical
    // tools/call params — the SDK lifts inputResponses / requestState out of params —
    // so the default cache key is identical across every round. Caching would replay
    // the first round's input_required result forever and the tool could never
    // complete. Rule: never serve/store when the request carries per-round input, and
    // never store an input_required result (each embeds a single-use flow token).
    const mc = ctx.mcpContext
    const carriesRoundInput = mc.inputResponses !== undefined || mc.requestState() !== undefined
    if (carriesRoundInput) return next()

    // Default key partitions by auth identity (see _authPartition) so a result cached
    // for one identity is never served to another. A custom keyFn REPLACES this — its
    // owner is then responsible for any identity partitioning (see CacheKeyFn docs).
    const key = this._keyFn
      ? this._keyFn(ctx as MiddlewareContext)
      : `${ctx.method}:${CachingMiddleware._authPartition(ctx)}:${JSON.stringify(CachingMiddleware._withoutProgressToken(ctx.request))}`
    const entry = this._cache.get(key)
    if (entry && entry.expiresAt > Date.now()) return entry.value
    const result = await next()
    if (!isInputRequiredResultValue(result)) {
      const now = Date.now()
      // Every entry has the same TTL, so insertion order is expiry order. Drop the
      // expired ones here, or a server with ever-changing arguments keeps them all.
      for (const [oldKey, { expiresAt }] of this._cache) {
        if (expiresAt > now) break
        this._cache.delete(oldKey)
      }
      // Delete first: an overwrite would keep the entry's old place in the order.
      this._cache.delete(key)
      this._cache.set(key, { value: result, expiresAt: now + this.ttl })
    }
    return result
  }
}

/** True when a handler result is a multi-round-trip `input_required` round (never cacheable). */
function isInputRequiredResultValue(value: unknown): boolean {
  return (
    typeof value === 'object' &&
    value !== null &&
    (value as { resultType?: unknown }).resultType === 'input_required'
  )
}

/** Fixed-window counter rate limiter. Resets to full capacity after every windowMs interval. */
export class RateLimitingMiddleware implements Middleware {
  private _tokens: number
  private _lastRefill: number

  constructor(
    private readonly limit: number,
    private readonly windowMs: number = 60_000,
  ) {
    this._tokens = limit
    this._lastRefill = Date.now()
  }

  async onRequest(ctx: MiddlewareContext, next: Next): Promise<unknown> {
    const now = Date.now()
    if (now - this._lastRefill >= this.windowMs) {
      this._tokens = this.limit
      this._lastRefill = now
    }
    if (this._tokens <= 0) {
      throw new ProtocolError(ProtocolErrorCode.InvalidRequest, 'Rate limit exceeded')
    }
    this._tokens--
    return next()
  }
}

/** Rejects responses whose JSON serialisation exceeds maxBytes. */
export class SizeLimitingMiddleware implements Middleware {
  constructor(private readonly maxBytes: number) {}

  async onRequest(ctx: MiddlewareContext, next: Next): Promise<unknown> {
    const result = await next()
    // The tool call inside a task was measured already, and this adds the task's own fields to it.
    if (ctx.method === 'tasks/get') return result
    const size = Buffer.byteLength(JSON.stringify(result), 'utf8')
    if (size > this.maxBytes) {
      throw new ProtocolError(
        ProtocolErrorCode.InternalError,
        `Response size (${size} bytes) exceeds limit (${this.maxBytes} bytes)`,
      )
    }
    return result
  }
}

/**
 * Normalises errors thrown by handlers to proper MCP shapes:
 * - tools/call plain errors → { isError: true, content: [...] }  (per MCP spec)
 * - tools/call McpError     → re-thrown as a protocol-level error
 * - all other methods       → McpError(InternalError, message)
 *
 * Re-throwing McpError from onCallTool ensures that middleware-level errors
 * (e.g. from RateLimitingMiddleware or SizeLimitingMiddleware stacked before
 * this middleware) always propagate as protocol errors and are never silently
 * converted to isError:true tool responses.
 */
export class ErrorNormalizationMiddleware implements Middleware {
  async onCallTool(ctx: MiddlewareContext, next: Next): Promise<unknown> {
    try {
      return await next()
    } catch (err) {
      if (err instanceof ProtocolError) throw err
      return toolErrorResult(err)
    }
  }

  async onRequest(ctx: MiddlewareContext, next: Next): Promise<unknown> {
    try {
      return await next()
    } catch (err) {
      if (err instanceof ProtocolError) throw err
      throw new ProtocolError(
        ProtocolErrorCode.InternalError,
        err instanceof Error ? err.message : String(err),
      )
    }
  }
}

function cancellationError(): ProtocolError {
  return new ProtocolError(ProtocolErrorCode.InternalError, 'Request was cancelled by the client')
}

export class MiddlewareServer extends TracedServer {
  stateless = false
  finishCancelledRequests = false

  protected override buildContext(base: BaseContext, info?: MessageExtraInfo): ServerContext {
    const ctx = super.buildContext(base, info)
    if (this.finishCancelledRequests && ctx.sessionId && ctx.http?.req) {
      const { id, signal } = ctx.mcpReq
      signal.addEventListener('abort', () => {
        const { code, message } = cancellationError()
        void this.transport?.send({ jsonrpc: '2.0', id, error: { code, message } })
          .catch((err) => this.onerror?.(err))
      }, { once: true })
    }
    return ctx
  }
}

/**
 * Stops waiting for a cancelled request on stdio and legacy HTTP. Pass
 * `mcp.getContext().signal` to `fetch` or other operations to stop the work too.
 * On stateless legacy HTTP, the call and cancellation must reach the same instance.
 * On modern HTTP, the SDK signals cancellation when the response stream closes.
 */
export class CancellationMiddleware implements Middleware {
  private readonly _inFlight = new Map<string | number, AbortController>()

  setup(server: Server): void {
    if (!(server instanceof MiddlewareServer)) return
    if (!server.stateless) {
      server.finishCancelledRequests = true
      return
    }
    server.setNotificationHandler('notifications/cancelled', (notification) => {
      const { requestId } = notification.params
      if (requestId !== undefined) this._inFlight.get(requestId)?.abort()
    })
  }

  async onRequest(ctx: MiddlewareContext, next: Next): Promise<unknown> {
    const { mcpContext } = ctx
    const { http } = mcpContext
    const request = http && sessionlessRequests.get(http)
    if (request?.kind === 'modern-http') return next()
    if (mcpContext.signal.aborted) throw cancellationError()

    let controller: AbortController | undefined
    if (request?.kind === 'stateless-http') {
      controller = new AbortController()
      this._inFlight.set(request.id, controller)
      mcpContext.signal = AbortSignal.any([mcpContext.signal, controller.signal])
    }
    const { signal } = mcpContext
    let onAbort!: () => void
    const abortPromise = new Promise<never>((_, reject) => {
      onAbort = () => reject(cancellationError())
      signal.addEventListener('abort', onAbort, { once: true })
    })
    try {
      return await Promise.race([next(), abortPromise])
    } finally {
      signal.removeEventListener('abort', onAbort)
      if (request && controller && this._inFlight.get(request.id) === controller) this._inFlight.delete(request.id)
    }
  }
}
