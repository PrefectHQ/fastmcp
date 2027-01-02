import type { Client } from './client.js'
import type { CacheableRequestOptions, CallToolOptions, IToolsClient, RequestOptions } from './interfaces.js'
import type { CallToolResult, Skill, SkillContents, Tool } from './results.js'

/** The client and upstream name behind a tool name listed by a {@link ClientGroup}. */
export interface ToolRoute {
  serverName: string
  client: Client
  /** The name the server itself advertises. */
  upstreamName: string
}

/**
 * Lists and calls tools across independent clients you configured yourself.
 *
 * Each client keeps its own connection, handlers, and protocol era. The group
 * lists every tool as `{server}_{tool}` and routes each call to the client that
 * advertised it.
 */
export class ClientGroup implements IToolsClient {
  /** The group's clients, keyed by server name. */
  readonly clients: ReadonlyMap<string, Client>
  private _refCount = 0
  /** One entry per `connect()` still running. `close()` removes an entry to cancel it. */
  private _connecting = new Set<symbol>()
  private _toolRoutes = new Map<string, ToolRoute>()
  private _catalogLoaded = false
  private _listRequest = 0
  private _lastAppliedListRequest = 0
  private _pendingRefreshes = 0

  constructor(clients: Record<string, Client>) {
    this.clients = new Map(Object.entries(clients))
    if (this.clients.size === 0) throw new Error('ClientGroup requires at least one client')
  }

  /** Builds a group and connects it, ready for `await using`. */
  static async connect(clients: Record<string, Client>): Promise<ClientGroup> {
    const group = new ClientGroup(clients)
    await group.connect()
    return group
  }

  // -------------------------------------------------------------------------
  // Lifecycle
  // -------------------------------------------------------------------------

  /**
   * Connects every client. If any fail, releases the others and throws an
   * `AggregateError` that names each failed server and holds the original errors.
   * Ref-counted like `Client`: match each `connect()` with one `close()`.
   */
  async connect(): Promise<void> {
    const connected: Client[] = []
    const failures: Array<{ name: string; reason: unknown }> = []
    const attempt = Symbol('connect')
    this._connecting.add(attempt)
    const clients = [...this.clients]
    const results = await Promise.allSettled(clients.map(([, client]) => client.connect()))
    const closed = !this._connecting.delete(attempt)
    for (const [i, [name, client]] of clients.entries()) {
      const result = results[i]!
      if (result.status === 'fulfilled') connected.push(client)
      else failures.push({ name, reason: result.reason })
    }
    if (closed || failures.length > 0) {
      await Promise.allSettled(connected.map((client) => client.close()))
    }
    if (failures.length > 0) {
      const details = failures.map(
        ({ name, reason }) => `"${name}" (${reason instanceof Error ? reason.message : reason})`,
      )
      throw new AggregateError(
        failures.map(({ reason }) => reason),
        `ClientGroup could not connect: ${details.join(', ')}`,
      )
    }
    if (closed) throw new Error('ClientGroup was closed while connecting')
    this._refCount++
  }

  /** Releases the group's connections. A client its caller also connected stays open. */
  async close(): Promise<void> {
    // With no completed connect() to match, cancel one that is still running.
    // Releasing the clients here would drop connections their callers hold.
    if (this._refCount === 0) {
      const [attempt] = this._connecting
      if (attempt) this._connecting.delete(attempt)
      return
    }
    this._refCount--
    // A known route needs only its own client, so routes outlive the connection.
    // The next unknown name rediscovers tools from every server.
    if (this._refCount === 0) this._catalogLoaded = false
    await Promise.allSettled([...this.clients.values()].map((client) => client.close()))
  }

  async [Symbol.asyncDispose](): Promise<void> {
    await this.close()
  }

  // -------------------------------------------------------------------------
  // Tools (IToolsClient)
  // -------------------------------------------------------------------------

  /**
   * Lists every client's tools as `{server}_{tool}` and refreshes the routes.
   * Asks every server by default. Pass `cacheMode: 'use'` to accept lists that
   * are still fresh in the clients' response caches. During a pending refresh,
   * overlapping listings also ask the servers to avoid restoring stale routes.
   */
  async listTools(options?: CacheableRequestOptions): Promise<Tool[]> {
    this._assertConnected()
    const request = ++this._listRequest
    // A cached list cannot safely supersede an in-flight server refresh.
    // Ask the server during that overlap so both snapshots are comparable.
    let cacheMode = options?.cacheMode ?? 'refresh'
    if (cacheMode === 'use' && this._pendingRefreshes > 0) cacheMode = 'refresh'
    if (cacheMode !== 'use') this._pendingRefreshes++
    let listings
    try {
      listings = await Promise.all(
        [...this.clients].map(async ([serverName, client]) => ({
          serverName,
          client,
          serverTools: await client.listTools({ ...options, cacheMode }),
        })),
      )
    } finally {
      if (cacheMode !== 'use') this._pendingRefreshes--
    }

    const tools: Tool[] = []
    const routes = new Map<string, ToolRoute>()
    for (const { serverName, client, serverTools } of listings) {
      for (const tool of serverTools) {
        const name = `${serverName}_${tool.name}`
        if (routes.has(name)) throw new Error(`Tool name collision: "${name}"`)
        routes.set(name, { serverName, client, upstreamName: tool.name })
        tools.push({ ...tool, name })
      }
    }
    if (request > this._lastAppliedListRequest) {
      this._lastAppliedListRequest = request
      this._toolRoutes = routes
      this._catalogLoaded = true
    }
    return tools
  }

  /**
   * Finds the client and upstream name behind a listed tool name. The first
   * call lists the tools, under the same `options`, if `listTools()` has not run.
   */
  async resolveTool(name: string, options?: RequestOptions): Promise<ToolRoute> {
    if (!this._toolRoutes.has(name) && !this._catalogLoaded) {
      await this.listTools({ ...options, cacheMode: 'use' })
    }
    const route = this._toolRoutes.get(name)
    if (!route) {
      throw new Error(
        `Unknown tool: "${name}". If a server changed its tools, call listTools() to refresh them.`,
      )
    }
    this._connectedClient(route.serverName)
    return route
  }

  async callTool<TData = unknown>(
    name: string,
    args?: Record<string, unknown>,
    options?: CallToolOptions,
  ): Promise<CallToolResult<TData>> {
    const { client, upstreamName } = await this.resolveTool(name, options)
    return client.callTool<TData>(upstreamName, args, options)
  }

  /** Returns the full result including isError without throwing. */
  async callToolRaw<TData = unknown>(
    name: string,
    args?: Record<string, unknown>,
    options?: CallToolOptions,
  ): Promise<CallToolResult<TData>> {
    const { client, upstreamName } = await this.resolveTool(name, options)
    return client.callToolRaw<TData>(upstreamName, args, options)
  }

  // -------------------------------------------------------------------------
  // Skills (SEP-2640 extension)
  // -------------------------------------------------------------------------

  /**
   * Lists skills keyed by server name, since a skill URI is only unique within
   * one server. Leaves out clients whose `supportsSkills()` is false.
   */
  async listSkills(options?: RequestOptions): Promise<Record<string, Skill[]>> {
    this._assertConnected()
    const supported = [...this.clients].filter(([, client]) => client.supportsSkills())
    return Object.fromEntries(
      await Promise.all(
        supported.map(async ([name, client]) => [name, await client.listSkills(options)] as const),
      ),
    )
  }

  /** Fetches one skill entry from the named server. */
  async getSkill(serverName: string, uri: string, options?: RequestOptions): Promise<Skill> {
    return this._connectedClient(serverName).getSkill(uri, options)
  }

  /** Reads one skill's files from the named server. See `Client.readSkill()`. */
  async readSkill(
    serverName: string,
    uri: string,
    options?: RequestOptions,
  ): Promise<SkillContents> {
    return this._connectedClient(serverName).readSkill(uri, options)
  }

  // -------------------------------------------------------------------------
  // Private helpers
  // -------------------------------------------------------------------------

  private _assertConnected(): void {
    const disconnected = [...this.clients].filter(([, client]) => !client.isConnected())
    if (disconnected.length > 0) {
      const names = disconnected.map(([name]) => `"${name}"`).join(', ')
      throw new Error(`ClientGroup clients are not connected: ${names}`)
    }
  }

  private _connectedClient(serverName: string): Client {
    const client = this.clients.get(serverName)
    if (!client) throw new Error(`Unknown ClientGroup server: "${serverName}"`)
    if (!client.isConnected()) {
      throw new Error(`ClientGroup client for server "${serverName}" is not connected`)
    }
    return client
  }
}
