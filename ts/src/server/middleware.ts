import { ProtocolError, ProtocolErrorCode, Server } from "@modelcontextprotocol/server";
import { createHash } from 'node:crypto'
import type { McpContext } from './context'
import type { ResolvedLogger } from './logger'
import { toolErrorResult } from './telemetry'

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
  private readonly _writeOrder = this._cache.keys()
  private _oldestKey?: string

  /**
   * Side-effectful control RPCs that must never be cached. The cache keys on method
   * + params, but these methods MUTATE per-session state (the resource subscription
   * set) instead of computing a pure function of their params. A repeated
   * `resources/subscribe` sends byte-identical params, so serving the cached `{}`
   * would skip the handler: after subscribe → unsubscribe → subscribe within the
   * TTL the client believes it re-subscribed, but the server never re-added the URI
   * and `notifyResourceUpdated` delivers nothing. Same class as the inputRequired
   * exclusion in `onRequest`.
   *
   * `completion/complete` is deliberately NOT here: it is read-only — a pure
   * function of `ref` + `argument` with no state mutation — so caching it is correct,
   * exactly like `tools/list` or `resources/read`. (Its auth-per-identity concern is
   * the same one every read method has and is handled by the default key's auth
   * partitioning — see _authPartition — not by excluding it here.)
   */
  private static readonly _nonCacheableMethods = new Set<string>([
    'resources/subscribe',
    'resources/unsubscribe',
  ])

  constructor(
    readonly ttl: number = 60_000,
    private readonly _keyFn?: CacheKeyFn,
  ) {}

  private _delete(key: string): void {
    if (key === this._oldestKey) this._oldestKey = undefined
    this._cache.delete(key)
  }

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
    // Side-effectful control RPC exclusion: never serve or store a method that
    // mutates per-session state (see _nonCacheableMethods).
    if (CachingMiddleware._nonCacheableMethods.has(ctx.method)) return next()
    if (ctx.method.startsWith('skills/')) return next()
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

    // A fixed TTL makes write order expiry order. Reuse the iterator to avoid
    // rescanning deleted slots. Advancing it on an empty map would exhaust it.
    const now = Date.now()
    while (this._cache.size > 0) {
      this._oldestKey ??= this._writeOrder.next().value!
      if (this._cache.get(this._oldestKey)!.expiresAt > now) break
      this._delete(this._oldestKey)
    }

    const entry = this._cache.get(key)
    if (entry && entry.expiresAt > now) return entry.value
    const result = await next()
    if (!isInputRequiredResultValue(result)) {
      // Another miss may have filled this key while we awaited next(). Move it to the end.
      this._delete(key)
      this._cache.set(key, { value: result, expiresAt: Date.now() + this.ttl })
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

/**
 * Intercepts `notifications/cancelled` from the client and aborts the matching
 * in-flight handler via Promise.race + AbortController.
 *
 * KNOWN GAP (2026-07-28): this only covers legacy (2025-era) and stdio cancellation.
 * On a modern Streamable HTTP connection, the SDK signals cancellation by closing the
 * request's response stream rather than sending `notifications/cancelled` — the client
 * is correctly told the call was cancelled either way, but a handler registered here
 * keeps running server-side to completion on the modern path, since this middleware
 * never observes that stream closure. The SDK exposes it per-request as
 * `ctx.mcpReq.signal` (a `BaseContext` field, present on every era) — unifying this
 * middleware with that signal (so long-running handlers actually stop executing on
 * both eras) is tracked as follow-up work, not yet implemented here.
 */
export class CancellationMiddleware implements Middleware {
  private readonly _inFlight = new Map<string, AbortController>()

  setup(server: Server): void {
    server.setNotificationHandler('notifications/cancelled', (notification) => {
      const requestId = String(notification.params.requestId)
      this._inFlight.get(requestId)?.abort()
    })
  }

  async onRequest(ctx: MiddlewareContext, next: Next): Promise<unknown> {
    const { requestId } = ctx.mcpContext
    if (!requestId) return next()

    const controller = new AbortController()
    this._inFlight.set(requestId, controller)

    const abortPromise = new Promise<never>((_, reject) => {
      controller.signal.addEventListener('abort', () =>
        reject(new ProtocolError(ProtocolErrorCode.InternalError, 'Request was cancelled by the client')),
      )
    })

    try {
      return await Promise.race([next(), abortPromise])
    } finally {
      this._inFlight.delete(requestId)
    }
  }
}
