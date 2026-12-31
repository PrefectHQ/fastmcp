import { isDeepStrictEqual } from 'node:util'
import { SkillsClient, SKILLS_EXTENSION_ID } from '@modelcontextprotocol/client/ext/skills'
import { ProtocolError } from '@modelcontextprotocol/client'
import { Client } from "@modelcontextprotocol/client";
import type { CallToolResult } from "@modelcontextprotocol/client";
import { parseTemplate } from 'url-template'
import { FastMCP } from './FastMCP'
import { ToolResult } from './tool'
import { ResourceResult } from './resource'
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

function isMethodNotFound(err: unknown): boolean {
  return (err as { code?: number } | null)?.code === -32601
}

/** Log a swallowed probe failure at the right severity: a missing capability
 * (method not found) is normal and logged at debug; anything else is a real
 * failure worth a warn. */
function logProbeFailure(
  logger: ResolvedLogger,
  what: string,
  err: unknown,
  hasCached = false,
): void {
  if (isMethodNotFound(err)) {
    logger.debug(`proxied server does not support ${what}`, { component: 'proxy' })
  } else if (hasCached) {
    logger.warn(`proxied server ${what} refresh failed; keeping cached entries`, { component: 'proxy', error: err })
  } else {
    logger.warn(`proxied server ${what} probe failed; serving none`, { component: 'proxy', error: err })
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
  const proxiedStaticResources = new Set<string>()
  const proxiedResourceTemplates = new Set<string>()
  const pendingStaticMirrors = new Set<string>()
  const pendingTemplateMirrors = new Set<string>()
  const proxiedPrompts = new Map<string, {
    config: PromptConfig
    handler: (args?: Record<string, string>) => Promise<PromptResult>
  }>()

  // Per-type timestamp of last successful sync (0 forces an immediate resync on first list request).
  const lastSync = { tools: 0, resources: 0, resourceTemplates: 0, prompts: 0 }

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
          // Zod infers _meta on content items as Record<string,unknown> but
          // CallToolResult types it more specifically — identical at runtime.
          return new ToolResult(result as unknown as CallToolResult)
        },
      )
      proxiedTools.set(tool.name, config)
    }

    lastSync.tools = Date.now()
  }

  let resourceRequest = 0
  let lastAppliedResourceRequest = 0
  let templateRequest = 0
  let lastAppliedTemplateRequest = 0

  async function resyncStaticResources(): Promise<void> {
    const request = ++resourceRequest
    let resources: Awaited<ReturnType<Client['listResources']>>['resources']
    try {
      // client.listResources() with no cursor auto-aggregates every page for us.
      ;({ resources } = await client.listResources())
    } catch (err) {
      if (request < lastAppliedResourceRequest) return
      logProbeFailure(logger, 'resources', err, proxiedStaticResources.size > 0)
      if (isMethodNotFound(err)) lastSync.resources = Date.now()
      return
    }
    if (request < lastAppliedResourceRequest) return
    lastAppliedResourceRequest = request

    const incoming = new Set(resources.map((r) => r.uri))
    for (const uri of proxiedStaticResources) {
      if (!incoming.has(uri)) {
        if (!proxiedResourceTemplates.has(uri)) proxy._removeResource(uri)
        proxiedStaticResources.delete(uri)
        pendingStaticMirrors.delete(uri)
      }
    }

    for (const resource of resources) {
      if (proxiedStaticResources.has(resource.uri) && !pendingStaticMirrors.has(resource.uri)) {
        continue
      }
      try {
        proxy.resource(
          {
            uri: resource.uri,
            name: resource.name,
            ...(resource.description !== undefined ? { description: resource.description } : {}),
            ...(resource.mimeType !== undefined ? { mimeType: resource.mimeType } : {}),
          },
          async () => {
            const result = await client.readResource({ uri: resource.uri })
            return new ResourceResult(
              result.contents as Array<{
                uri: string
                mimeType?: string
                text?: string
                blob?: string
              }>,
            )
          },
        )
        if (forwardsSkills) proxy._markSkillResourceOwner(resource.uri, skillOwner)
        proxiedStaticResources.add(resource.uri)
        pendingStaticMirrors.delete(resource.uri)
      } catch (error) {
        logger.warn('Error registering proxied resource', { component: 'proxy', uri: resource.uri, error })
        proxiedStaticResources.add(resource.uri)
        pendingStaticMirrors.add(resource.uri)
      }
    }

    lastSync.resources = Date.now()
  }

  async function resyncResourceTemplates(): Promise<void> {
    const request = ++templateRequest
    let resourceTemplates: Awaited<ReturnType<Client['listResourceTemplates']>>['resourceTemplates']
    try {
      // client.listResourceTemplates() with no cursor auto-aggregates every page for us.
      ;({ resourceTemplates } = await client.listResourceTemplates())
    } catch (err) {
      if (request < lastAppliedTemplateRequest) return
      logProbeFailure(logger, 'resource templates', err, proxiedResourceTemplates.size > 0)
      if (isMethodNotFound(err)) lastSync.resourceTemplates = Date.now()
      return
    }
    if (request < lastAppliedTemplateRequest) return
    lastAppliedTemplateRequest = request

    const incoming = new Set(resourceTemplates.map((t) => t.uriTemplate))
    for (const uriTemplate of proxiedResourceTemplates) {
      if (!incoming.has(uriTemplate)) {
        if (!proxiedStaticResources.has(uriTemplate)) proxy._removeResource(uriTemplate)
        proxiedResourceTemplates.delete(uriTemplate)
        pendingTemplateMirrors.delete(uriTemplate)
      }
    }

    for (const template of resourceTemplates) {
      const uriTemplate = template.uriTemplate
      if (proxiedResourceTemplates.has(uriTemplate) && !pendingTemplateMirrors.has(uriTemplate)) {
        continue
      }
      let expander: ReturnType<typeof parseTemplate>
      try {
        expander = parseTemplate(uriTemplate)
      } catch (error) {
        logger.warn('Invalid proxied resource template URI', { component: 'proxy', uriTemplate, error })
        continue
      }
      try {
        proxy.resource(
          {
            uri: uriTemplate,
            name: template.name,
            ...(template.description !== undefined
              ? { description: template.description }
              : {}),
            ...(template.mimeType !== undefined ? { mimeType: template.mimeType } : {}),
          },
          async (params?: Record<string, string>) => {
            const actualUri = params ? expander.expand(params) : uriTemplate
            const result = await client.readResource({ uri: actualUri })
            return new ResourceResult(
              result.contents as Array<{
                uri: string
                mimeType?: string
                text?: string
                blob?: string
              }>,
            )
          },
        )
        if (forwardsSkills) proxy._markSkillResourceOwner(uriTemplate, skillOwner)
        proxiedResourceTemplates.add(uriTemplate)
        pendingTemplateMirrors.delete(uriTemplate)
      } catch (error) {
        logger.warn('Error registering proxied resource template', { component: 'proxy', uriTemplate, error })
        proxiedResourceTemplates.add(uriTemplate)
        pendingTemplateMirrors.add(uriTemplate)
      }
    }

    lastSync.resourceTemplates = Date.now()
  }

  async function resyncResources(): Promise<void> {
    await Promise.all([
      resyncStaticResources().catch(() => {}),
      resyncResourceTemplates().catch(() => {}),
    ])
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
        if (Date.now() - lastSync.resources > cacheTtl) await resyncStaticResources().catch(() => {})
        return next()
      },
      async onListResourceTemplates(ctx, next) {
        if (Date.now() - lastSync.resourceTemplates > cacheTtl) await resyncResourceTemplates().catch(() => {})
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
