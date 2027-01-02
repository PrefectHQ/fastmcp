import { isDeepStrictEqual } from 'node:util'
import { SkillsClient, SKILLS_EXTENSION_ID } from '@modelcontextprotocol/client/ext/skills'
import { ProtocolError } from '@modelcontextprotocol/client'
import { Client } from "@modelcontextprotocol/client";
import type { CallToolResult, Resource, ResourceTemplateType } from '@modelcontextprotocol/client'
import { parseTemplate } from 'url-template'
import { FastMCP } from './FastMCP'
import { AUTO_STRUCTURED_OUTPUT, ToolResult } from './tool'
import { isUriTemplate, ResourceResult } from './resource'
import { PromptResult } from './prompt'
import type { PromptConfig, PromptMessage } from './prompt'
import type { Logger, ResolvedLogger, FrameworkLogLevel } from './logger'

type StdioTransport = {
  /** Forward Skills discovery and files from a modern backend. Default false. */
  skills?: boolean
  type: 'stdio'
  command: string
  args?: string[]
  env?: Record<string, string>
  cwd?: string
  /** How long (ms) before the proxy re-fetches component lists. Default 30 000. Set 0 for notifications-only. */
  cacheTtl?: number
  /** Framework logger for the proxy's own FastMCP instance. Defaults to the stderr sink. */
  logger?: Logger
  /** Framework log level for the proxy's own FastMCP instance. */
  logLevel?: FrameworkLogLevel
}

type HttpTransport = {
  /** Forward Skills discovery and files from a modern backend. Default false. */
  skills?: boolean
  type: 'http'
  url: string
  requestInit?: RequestInit
  /** How long (ms) before the proxy re-fetches component lists. Default 30 000. Set 0 for notifications-only. */
  cacheTtl?: number
  /** Framework logger for the proxy's own FastMCP instance. Defaults to the stderr sink. */
  logger?: Logger
  /** Framework log level for the proxy's own FastMCP instance. */
  logLevel?: FrameworkLogLevel
}

export type ProxyTransport = StdioTransport | HttpTransport

function logProbeFailure(logger: ResolvedLogger, what: string, err: unknown): void {
  const code = (err as { code?: number } | null)?.code
  if (code === -32601) {
    logger.debug(`proxied server does not support ${what}`, { component: 'proxy' })
  } else {
    logger.warn(`proxied server ${what} probe failed`, { component: 'proxy', error: err })
  }
}

/**
 * Build a FastMCP proxy around an already-connected MCP Client.
 * Exported to enable testing with in-memory transports.
 */
export async function buildProxyFromClient(
  client: Client,
  options?: { skills?: boolean; cacheTtl?: number; name?: string; logger?: Logger; logLevel?: FrameworkLogLevel },
): Promise<FastMCP> {
  const cacheTtl = options?.cacheTtl ?? 30_000

  const serverInfo = client.getServerVersion()
  const proxyName = options?.name ?? serverInfo?.name ?? 'proxy'
  const proxyVersion = serverInfo?.version ?? '0.0.1'

  const proxy = new FastMCP({
    name: proxyName,
    version: proxyVersion,
    ...(options?.logger !== undefined ? { logger: options.logger } : {}),
    ...(options?.logLevel !== undefined ? { logLevel: options.logLevel } : {}),
  })
  const logger = proxy._logger
  const skills = options?.skills ? new SkillsClient(client) : undefined
  const forwardsSkills = skills?.supported && client.getProtocolEra() === 'modern'
  const skillOwner = {}
  if (forwardsSkills) {
    proxy._addSkillSource(async (_ctx, uri) => {
      let entries
      if (uri) {
        try { entries = [(await skills.get(uri)).skill] } catch (error) {
          if (error instanceof ProtocolError && error.code === -32602) return []
          throw error
        }
      } else entries = (await skills.list()).skills
      return entries.map((entry) => ({
        entry,
        owner: skillOwner,
        async read(uri: string) {
          const result = await client.readResource({ uri })
          if (result.contents.length !== 1 || result.contents[0].uri !== uri) throw new Error(`Invalid proxied skill resource: ${uri}`)
          const content = result.contents[0]
          if ('text' in content) return new TextEncoder().encode(content.text)
          return new Uint8Array(Buffer.from(content.blob, 'base64'))
        },
      }))
    })
  }

  // Track which component identifiers were registered by this proxy so we can diff on resync.
  const proxiedTools = new Map<string, unknown>()
  type ResourceList = {
    lastRequest: number
    handlers: Map<string, ReturnType<typeof resourceHandler>>
  }
  const proxiedResources: ResourceList = { lastRequest: 0, handlers: new Map() }
  const proxiedTemplates: ResourceList = { lastRequest: 0, handlers: new Map() }
  const proxiedPrompts = new Map<string, {
    config: PromptConfig
    handler: (args?: Record<string, string>) => Promise<PromptResult>
  }>()

  // Per-type timestamp of the last sync (0 forces an immediate resync on first list request).
  const lastSync = { tools: 0, resources: 0, prompts: 0 }

  async function resyncTools(): Promise<void> {
    // client.listTools() with no cursor auto-aggregates every page for us (v2 SDK
    // behavior — see ClientOptions.listMaxPages, default cap 64 pages).
    const { tools } = await client.listTools()

    const incoming = new Set(tools.map((t) => t.name))

    for (const name of proxiedTools.keys()) {
      if (!incoming.has(name)) {
        proxy._removeTool(name)
        proxiedTools.delete(name)
      }
    }

    for (const tool of tools) {
      const config = {
        name: tool.name,
        ...(tool.title !== undefined ? { title: tool.title } : {}),
        description: tool.description ?? tool.name,
        inputSchema: (tool.inputSchema as Record<string, unknown>) ?? {},
        ...(tool.outputSchema !== undefined
          ? { outputSchema: tool.outputSchema as Record<string, unknown> }
          : {}),
        ...(tool.annotations !== undefined ? { annotations: tool.annotations } : {}),
      }
      // Every registration sends list_changed to clients, so skip tools that did not change.
      if (isDeepStrictEqual(proxiedTools.get(tool.name), config)) continue
      // Registering a known name replaces it in place.
      proxy.tool(
        config,
        async (args: unknown) => {
          const result = await client.callTool(
            { name: tool.name, arguments: args as Record<string, unknown> }
          )
          const callResult = result as unknown as CallToolResult
          // A 2026-07-28 backend sends natural `structuredContent` (never a 2025 `{ result }`
          // wire envelope), so mark structured outputs with `AUTO_STRUCTURED_OUTPUT` to keep
          // `FastMCP`'s `authorWrapped` heuristic from mistaking a domain `{ result: ... }`
          // object under a union/nullable `outputSchema` for an already-wrapped legacy envelope.
          const markedResult =
            tool.outputSchema !== undefined &&
            client.getProtocolEra() === 'modern' &&
            callResult.structuredContent !== undefined
              ? ({ ...callResult, [AUTO_STRUCTURED_OUTPUT]: true } as CallToolResult)
              : callResult
          return new ToolResult(markedResult)
        },
      )
      proxiedTools.set(tool.name, config)
    }

    lastSync.tools = Date.now()
  }

  let resourceRequest = 0

  function resourceHandler(uri: string) {
    const expander = isUriTemplate(uri) ? parseTemplate(uri) : undefined
    return async (params?: Record<string, string>) => {
      const actualUri = expander && params ? expander.expand(params) : uri
      const result = await client.readResource({ uri: actualUri })
      return new ResourceResult(result.contents as ResourceResult['contents'])
    }
  }

  async function resyncResources(): Promise<void> {
    const request = ++resourceRequest
    const resources = await client.listResources().catch(err => logProbeFailure(logger, 'resources', err))
    const templates = await client.listResourceTemplates().catch(err => logProbeFailure(logger, 'resource templates', err))
    if (resources) applyResourceList(proxiedResources, request, resources.resources)
    if (templates) applyResourceList(proxiedTemplates, request, templates.resourceTemplates)
    if (request === resourceRequest) lastSync.resources = Date.now()
  }

  function applyResourceList(list: ResourceList, request: number, entries: Resource[] | ResourceTemplateType[]): void {
    if (request < list.lastRequest) return
    list.lastRequest = request
    const incoming = new Set<string>()

    for (const entry of entries) {
      const uri = 'uri' in entry ? entry.uri : entry.uriTemplate
      incoming.add(uri)
      const current = proxy._getRegisteredResource(uri)
      const previousHandler = list.handlers.get(uri)
      if (current?.handler !== previousHandler) continue
      const { name, description, mimeType } = entry
      const config = { uri, name, description, mimeType }
      const unchanged = current && isDeepStrictEqual(current.config, config)
      try {
        if (unchanged) {
          proxy._syncResourceMounts(current)
          continue
        }
        const handler = previousHandler ?? resourceHandler(uri)
        list.handlers.set(uri, handler)
        proxy.resource(config, handler)
      } catch (error) {
        if (unchanged) continue
        logger.warn('Error registering proxied resource', { component: 'proxy', uri, error })
      }
      if (forwardsSkills) proxy._markSkillResourceOwner(uri, skillOwner)
    }

    for (const [uri, handler] of list.handlers) {
      if (!incoming.has(uri)) {
        if (proxy._getRegisteredResource(uri)?.handler === handler) proxy._removeResource(uri)
        list.handlers.delete(uri)
      }
    }
  }

  let promptRequest = 0
  let lastAppliedPromptRequest = 0

  async function resyncPrompts(): Promise<void> {
    const request = ++promptRequest
    // client.listPrompts() with no cursor auto-aggregates every page for us.
    const { prompts } = await client.listPrompts()
    if (request < lastAppliedPromptRequest) return
    lastAppliedPromptRequest = request

    const incoming = new Set(prompts.map((p) => p.name))

    for (const name of proxiedPrompts.keys()) {
      if (!incoming.has(name)) {
        proxy._removePrompt(name)
        proxiedPrompts.delete(name)
      }
    }

    for (const { name, description, arguments: promptArgs } of prompts) {
      const config = {
        name,
        description,
        ...(promptArgs?.length ? { arguments: promptArgs } : {}),
      }
      const previous = proxiedPrompts.get(name)
      if (isDeepStrictEqual(previous?.config, config)) continue
      if (previous && !proxy._hasPromptHandler(name, previous.handler)) continue

      const handler = previous?.handler ?? (async (args?: Record<string, string>) => {
        const result = await client.getPrompt({ name, arguments: args })
        return new PromptResult(result.messages as PromptMessage[], result.description)
      })
      try {
        proxy.prompt(config, handler)
      } catch (error) {
        logger.warn('Error registering proxied prompt', { component: 'proxy', name, error })
        if (!proxy._hasPromptHandler(name, handler)) continue
      }
      proxiedPrompts.set(name, { config, handler })
    }

    lastSync.prompts = Date.now()
  }

  // Initial sync.
  await Promise.all([
    resyncTools().catch(() => {}),
    resyncResources().catch(() => {}),
    resyncPrompts().catch(() => {}),
  ])

  // Subscribe to backend change notifications for immediate resync.
  client.setNotificationHandler('notifications/tools/list_changed', () => {
    resyncTools().catch(() => {})
  })
  client.setNotificationHandler('notifications/resources/list_changed', () => {
    resyncResources().catch(() => {})
  })
  client.setNotificationHandler('notifications/prompts/list_changed', () => {
    resyncPrompts().catch(() => {})
  })

  // TTL-based lazy resync: re-fetch on list requests when the cache is stale.
  if (cacheTtl > 0) {
    proxy.use({
      async onListTools(ctx, next) {
        if (Date.now() - lastSync.tools > cacheTtl) await resyncTools().catch(() => {})
        return next()
      },
      async onListResources(ctx, next) {
        if (Date.now() - lastSync.resources > cacheTtl) await resyncResources().catch(() => {})
        return next()
      },
      async onListResourceTemplates(ctx, next) {
        if (Date.now() - lastSync.resources > cacheTtl) await resyncResources().catch(() => {})
        return next()
      },
      async onListPrompts(ctx, next) {
        if (Date.now() - lastSync.prompts > cacheTtl) await resyncPrompts().catch(() => {})
        return next()
      },
    })
  }

  proxy._addCloseCallback(async () => {
    await client.close()
  })

  return proxy
}

/**
 * Create a FastMCP instance that proxies all requests to a remote MCP server.
 * The returned instance can be mounted onto a parent server via `parent.mount(proxy)`.
 *
 * Component lists (tools, resources, prompts) are kept in sync via:
 *  - Change notifications from the backend (immediate resync)
 *  - TTL-based lazy resync on each list request (configurable via `cacheTtl`, default 30 s)
 */
export async function createProxy(config: ProxyTransport, name?: string): Promise<FastMCP> {
  let transport: import('@modelcontextprotocol/client').Transport

  if (config.type === 'stdio') {
    const { StdioClientTransport } = await import('@modelcontextprotocol/client/stdio')
    transport = new StdioClientTransport({
      command: config.command,
      args: config.args,
      env: config.env,
      cwd: config.cwd,
    })
  } else {
    const { StreamableHTTPClientTransport } = await import(
      '@modelcontextprotocol/client'
    )
    transport = new StreamableHTTPClientTransport(new URL(config.url), {
      requestInit: config.requestInit,
    })
  }

  const client = new Client(
    { name: name ?? 'fastmcp-proxy', version: '0.0.1' },
    { capabilities: config.skills ? { extensions: { [SKILLS_EXTENSION_ID]: {} } } : {},
      ...(config.skills ? { versionNegotiation: { mode: 'auto' as const } } : {}) },
  )

  await client.connect(transport)

  return buildProxyFromClient(client, {
    skills: config.skills,
    cacheTtl: config.cacheTtl,
    name,
    logger: config.logger,
    logLevel: config.logLevel,
  })
}
