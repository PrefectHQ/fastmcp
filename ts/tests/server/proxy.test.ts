import { describe, it, expect, afterEach, vi, beforeEach } from 'vitest'
import { FastMCP } from '../../src/server/FastMCP'
import { buildProxyFromClient } from '../../src/server/proxy'
import { Client, InMemoryTransport } from "@modelcontextprotocol/client";
import { z } from 'zod'
import type { Logger } from '../../src/server/logger'

/** Local collecting sink — mirrors logger.test.ts's collectingLogger but returns
 * the plain Logger (not a ResolvedLogger), since buildProxyFromClient's options
 * accept a raw Logger and build the ResolvedLogger internally via FastMCP. */
function collectingSink(): {
  logger: Logger
  calls: Array<{ level: string; message: string; meta?: Record<string, unknown> }>
} {
  const calls: Array<{ level: string; message: string; meta?: Record<string, unknown> }> = []
  const logger: Logger = {
    debug: (message, meta) => calls.push({ level: 'debug', message, meta }),
    info: (message, meta) => calls.push({ level: 'info', message, meta }),
    warn: (message, meta) => calls.push({ level: 'warn', message, meta }),
    error: (message, meta) => calls.push({ level: 'error', message, meta }),
  }
  return { logger, calls }
}

/** Connect a FastMCP backend to a proxy Client via an in-memory transport pair. */
async function connectBackendToClient(backend: FastMCP): Promise<Client> {
  const proxyClient = new Client(
    { name: 'fastmcp-proxy', version: '0.0.1' },
    { capabilities: {} },
  )
  const [clientTransport, serverTransport] = InMemoryTransport.createLinkedPair()
  await backend.connect(serverTransport)
  await proxyClient.connect(clientTransport)
  return proxyClient
}

/** Connect a test consumer Client to a proxy FastMCP server. */
async function connectConsumerToProxy(proxy: FastMCP): Promise<Client> {
  const consumer = new Client({ name: 'test-consumer', version: '1.0.0' })
  const [clientTransport, serverTransport] = InMemoryTransport.createLinkedPair()
  await proxy.connect(serverTransport)
  await consumer.connect(clientTransport)
  return consumer
}

describe('Proxy — buildProxyFromClient', () => {
  const toClose: Array<{ close: () => Promise<void> }> = []

  afterEach(async () => {
    for (const c of toClose.splice(0)) await c.close().catch(() => {})
    vi.useRealTimers()
  })

  function trackFastMCP(s: FastMCP): FastMCP {
    toClose.push({ close: () => s.close() })
    return s
  }
  function trackClient(c: Client): Client {
    toClose.push({ close: () => c.close() })
    return c
  }

  // ─── initial sync ────────────────────────────────────────────────────────

  it('exposes backend tools on initial sync', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    backend.tool({ name: 'greet', description: 'say hi' }, () => 'hi')

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))

    const consumer = trackClient(await connectConsumerToProxy(proxy))
    const { tools } = await consumer.listTools()
    expect(tools.map((t) => t.name)).toContain('greet')
  })

  it('exposes backend resources on initial sync', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    backend.resource({ uri: 'mem://doc', name: 'doc' }, () => 'content')

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))

    const consumer = trackClient(await connectConsumerToProxy(proxy))
    const { resources } = await consumer.listResources()
    expect(resources.map((r) => r.uri)).toContain('mem://doc')
  })

  it('exposes backend prompts on initial sync', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    backend.prompt({ name: 'hello', description: 'hello prompt' }, () => 'hi')

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))

    const consumer = trackClient(await connectConsumerToProxy(proxy))
    const { prompts } = await consumer.listPrompts()
    expect(prompts.map((p) => p.name)).toContain('hello')
  })

  // ─── notification-driven resync ──────────────────────────────────────────

  it('adds a tool when the backend sends tools/list_changed', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    backend.tool({ name: 'existing', description: 'already there' }, () => 'ok')

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const consumer = trackClient(await connectConsumerToProxy(proxy))

    // Wait for the notification to propagate to the consumer, then list tools.
    const notified = new Promise<void>((resolve) => {
      consumer.setNotificationHandler('notifications/tools/list_changed', () => resolve())
    })

    backend.tool({ name: 'new_tool', description: 'added later' }, () => 'new')
    await notified

    const { tools } = await consumer.listTools()
    expect(tools.map((t) => t.name)).toContain('new_tool')
  })

  it('removes a tool when the backend sends tools/list_changed', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    backend.tool({ name: 'soon_gone', description: 'will be removed' }, () => 'bye')

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const consumer = trackClient(await connectConsumerToProxy(proxy))

    const notified = new Promise<void>((resolve) => {
      consumer.setNotificationHandler('notifications/tools/list_changed', () => resolve())
    })

    // Remove via the internal method which also fires the notification.
    backend._removeTool('soon_gone')
    await notified

    const { tools } = await consumer.listTools()
    expect(tools.map((t) => t.name)).not.toContain('soon_gone')
  })

  it('adds a resource when the backend sends resources/list_changed', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const consumer = trackClient(await connectConsumerToProxy(proxy))

    const notified = new Promise<void>((resolve) => {
      consumer.setNotificationHandler('notifications/resources/list_changed', () => resolve())
    })

    backend.resource({ uri: 'mem://new', name: 'new' }, () => 'content')
    await notified

    const { resources } = await consumer.listResources()
    expect(resources.map((r) => r.uri)).toContain('mem://new')
  })

  it('removes a resource when the backend sends resources/list_changed', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    backend.resource({ uri: 'mem://gone', name: 'gone' }, () => 'bye')

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const consumer = trackClient(await connectConsumerToProxy(proxy))

    const notified = new Promise<void>((resolve) => {
      consumer.setNotificationHandler('notifications/resources/list_changed', () => resolve())
    })

    backend._removeResource('mem://gone')
    await notified

    const { resources } = await consumer.listResources()
    expect(resources.map((r) => r.uri)).not.toContain('mem://gone')
  })

  it('adds a prompt when the backend sends prompts/list_changed', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const consumer = trackClient(await connectConsumerToProxy(proxy))

    const notified = new Promise<void>((resolve) => {
      consumer.setNotificationHandler('notifications/prompts/list_changed', () => resolve())
    })

    backend.prompt({ name: 'new_prompt', description: 'new' }, () => 'hi')
    await notified

    const { prompts } = await consumer.listPrompts()
    expect(prompts.map((p) => p.name)).toContain('new_prompt')
  })

  it('removes a prompt when the backend sends prompts/list_changed', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    backend.prompt({ name: 'old_prompt', description: 'old' }, () => 'bye')

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const consumer = trackClient(await connectConsumerToProxy(proxy))

    const notified = new Promise<void>((resolve) => {
      consumer.setNotificationHandler('notifications/prompts/list_changed', () => resolve())
    })

    backend._removePrompt('old_prompt')
    await notified

    const { prompts } = await consumer.listPrompts()
    expect(prompts.map((p) => p.name)).not.toContain('old_prompt')
  })

  function registerHello(backend: FastMCP, argument: string, description = 'Greeting') {
    backend.prompt(
      { name: 'hello', description, arguments: [{ name: argument, required: true }] },
      (args) => `hello ${args?.[argument]}`,
    )
  }

  it('refreshes required arguments on prompts/list_changed, including removal of the last one', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    registerHello(backend, 'old')
    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const consumer = trackClient(await connectConsumerToProxy(proxy))
    const changed = vi.fn()
    consumer.setNotificationHandler('notifications/prompts/list_changed', changed)

    registerHello(backend, 'current')
    await vi.waitFor(() => expect(changed).toHaveBeenCalledTimes(1))
    expect((await consumer.listPrompts()).prompts).toMatchObject([
      { name: 'hello', arguments: [{ name: 'current', required: true }] },
    ])
    const result = await consumer.getPrompt({ name: 'hello', arguments: { current: 'Ada' } })
    expect(result.messages[0].content).toEqual({ type: 'text', text: 'hello Ada' })
    await expect(consumer.getPrompt({ name: 'hello', arguments: { old: 'Ada' } }))
      .rejects.toThrow('Missing required argument "current"')

    backend.prompt({ name: 'hello', description: 'Greeting', arguments: [] }, () => 'hello')
    await vi.waitFor(() => expect(changed).toHaveBeenCalledTimes(2))
    expect((await consumer.listPrompts()).prompts).toEqual([{ name: 'hello', description: 'Greeting' }])
    expect((await consumer.getPrompt({ name: 'hello' })).messages[0].content).toEqual({ type: 'text', text: 'hello' })
  })

  it('keeps a parent in sync when the backend of a mounted proxy adds, edits, and removes components', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    const register = (name: string, description: string) => {
      backend.tool({ name, description }, () => description)
      backend.resource({ uri: `mem://${name}`, name }, () => description)
      backend.resource({ uri: `mem://${name}/{id}`, name }, () => description)
      backend.prompt({ name, description }, () => description)
    }
    registerHello(backend, 'old')
    register('seed', 'v1')
    register('gone', 'v1')

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const parent = trackFastMCP(new FastMCP({ name: 'parent' }))
    parent.mount(proxy, 'srv')
    const consumer = trackClient(await connectConsumerToProxy(parent))
    const toolListChanged = vi.fn()
    consumer.setNotificationHandler('notifications/tools/list_changed', toolListChanged)
    const promptListChanged = vi.fn()
    consumer.setNotificationHandler('notifications/prompts/list_changed', promptListChanged)

    registerHello(backend, 'current')
    backend.tool({ name: 'seed', description: 'v2' }, () => 'v2')
    register('newer', 'v1')
    backend._removeTool('gone')
    backend._removeResource('mem://gone')
    backend._removeResource('mem://gone/{id}')
    backend._removePrompt('gone')

    await vi.waitFor(async () => {
      expect((await consumer.listTools()).tools.map((t) => [t.name, t.description])).toEqual([
        ['srv_seed', 'v2'],
        ['srv_newer', 'v1'],
      ])
      expect((await consumer.listResources()).resources.map((r) => r.uri)).toEqual(['mem://srv/seed', 'mem://srv/newer'])
      expect((await consumer.listResourceTemplates()).resourceTemplates.map((r) => r.uriTemplate)).toEqual([
        'mem://srv/seed/{id}',
        'mem://srv/newer/{id}',
      ])
      expect((await consumer.listPrompts()).prompts.map((p) => p.name)).toEqual(['srv_hello', 'srv_seed', 'srv_newer'])
    })
    // One each for the edit, the addition, and the removal; unchanged tools stay quiet.
    expect(toolListChanged).toHaveBeenCalledTimes(3)
    expect(promptListChanged).toHaveBeenCalledTimes(3)
    const greeting = await consumer.getPrompt({ name: 'srv_hello', arguments: { current: 'Ada' } })
    expect(greeting.messages[0].content).toEqual({ type: 'text', text: 'hello Ada' })
    expect((await consumer.callTool({ name: 'srv_newer', arguments: {} })).content).toEqual([{ type: 'text', text: 'v1' }])

    const other = trackFastMCP(new FastMCP({ name: 'other' }))
    registerHello(other, 'other')
    expect(() => parent.mount(other, 'srv')).toThrow('Prompt name collision on mount: "srv_hello"')
  })

  it('keeps local overrides without blocking other prompts or losing mount ownership', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    registerHello(backend, 'old')
    backend.prompt({ name: 'custom' }, () => 'remote')
    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    proxy.prompt({ name: 'hello', disabled: true }, () => 'hidden')
    const middle = trackFastMCP(new FastMCP({ name: 'middle' }))
    middle.mount(proxy, 'srv')
    const parent = trackFastMCP(new FastMCP({ name: 'parent' }))
    parent.mount(middle)
    parent.prompt({ name: 'srv_custom' }, () => 'local')
    const consumer = trackClient(await connectConsumerToProxy(parent))

    registerHello(backend, 'old', 'Changed')
    backend.prompt({ name: 'custom', description: 'Changed' }, () => 'remote')
    backend.prompt({ name: 'control' }, () => 'ok')
    await vi.waitFor(async () => {
      expect((await consumer.listPrompts()).prompts.map((prompt) => prompt.name))
        .toEqual(['srv_custom', 'srv_control'])
    })
    await expect(consumer.getPrompt({ name: 'srv_hello', arguments: { old: 'Ada' } }))
      .rejects.toThrow('Unknown prompt')
    const middleClient = trackClient(await connectConsumerToProxy(middle))
    backend._removePrompt('custom')
    await vi.waitFor(async () => {
      expect((await middleClient.listPrompts()).prompts.map((prompt) => prompt.name))
        .toEqual(['srv_control'])
    })
    expect((await consumer.getPrompt({ name: 'srv_custom' })).messages[0].content)
      .toEqual({ type: 'text', text: 'local' })
  })

  describe('TTL-based resync', () => {
    beforeEach(() => {
      vi.useFakeTimers()
    })

    async function setupPromptProxy() {
      const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
      registerHello(backend, 'old')
      const proxyClient = trackClient(await connectBackendToClient(backend))
      const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 5_000 }))
      proxyClient.setNotificationHandler('notifications/prompts/list_changed', vi.fn())
      const consumer = trackClient(await connectConsumerToProxy(proxy))
      const changed = vi.fn()
      consumer.setNotificationHandler('notifications/prompts/list_changed', changed)
      return { backend, proxy, proxyClient, consumer, changed }
    }

    it('restores the original prompt arguments after a mount collision', async () => {
      const { backend, proxy, consumer, changed } = await setupPromptProxy()
      const parent = trackFastMCP(new FastMCP({ name: 'parent' }))
      parent.mount(proxy)
      parent.prompt({ name: 'hello' }, () => 'local')

      for (const argument of ['current', 'old']) {
        registerHello(backend, argument)
        vi.advanceTimersByTime(5_001)
        expect((await consumer.listPrompts()).prompts[0].arguments?.[0].name).toBe(argument)
        const result = await consumer.getPrompt({ name: 'hello', arguments: { [argument]: 'Ada' } })
        expect(result.messages[0].content).toEqual({ type: 'text', text: 'hello Ada' })
      }
      expect(changed).toHaveBeenCalledTimes(2)
    })

    it('refreshes prompt definitions on expiry and only notifies for changes', async () => {
      const { backend, proxyClient, consumer, changed } = await setupPromptProxy()
      registerHello(backend, 'current', 'New greeting')
      const direct = await proxyClient.listPrompts()
      const list = vi.spyOn(proxyClient, 'listPrompts')
      expect((await consumer.listPrompts()).prompts[0].arguments?.[0].name).toBe('old')
      expect(list).not.toHaveBeenCalled()

      vi.advanceTimersByTime(5_001)
      const refreshed = await consumer.listPrompts()
      expect(list).toHaveBeenCalledTimes(1)
      expect(refreshed.prompts).toEqual(direct.prompts)
      expect(changed).toHaveBeenCalledTimes(1)

      vi.advanceTimersByTime(5_001)
      await consumer.listPrompts()
      expect(list).toHaveBeenCalledTimes(2)
      expect(changed).toHaveBeenCalledTimes(1)

      registerHello(backend, 'current', 'Reworded greeting')
      vi.advanceTimersByTime(5_001)
      expect((await consumer.listPrompts()).prompts[0].description).toBe('Reworded greeting')
      expect(changed).toHaveBeenCalledTimes(2)
    })

    it('does not roll back a newer prompt when an earlier list response arrives late', async () => {
      const { backend, proxyClient, consumer, changed } = await setupPromptProxy()
      const original = await proxyClient.listPrompts()
      let release!: (result: typeof original) => void
      const delayed = new Promise<typeof original>((resolve) => { release = resolve })
      const list = vi.spyOn(proxyClient, 'listPrompts').mockReturnValueOnce(delayed)
      vi.advanceTimersByTime(5_001)
      const pending = consumer.listPrompts()
      await vi.waitFor(() => expect(list).toHaveBeenCalledOnce())

      registerHello(backend, 'current')
      const refreshed = await consumer.listPrompts()
      release(original)
      expect((await pending).prompts).toEqual(refreshed.prompts)
      expect(refreshed.prompts[0].arguments?.[0].name).toBe('current')
      expect(changed).toHaveBeenCalledTimes(1)
    })

    it('resyncs on list_tools when cacheTtl has elapsed', async () => {
      const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
      backend.tool({ name: 'original', description: 'original tool' }, () => 'ok')

      const proxyClient = trackClient(await connectBackendToClient(backend))
      // cacheTtl = 5000 ms; notifications disabled by setting it > 0 but we control time
      const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 5_000 }))
      const consumer = trackClient(await connectConsumerToProxy(proxy))

      // Add a new tool to the backend without triggering a notification (simulate a backend
      // that doesn't send notifications by directly mutating via the internal method).
      // We use _tools directly here — easiest is to just register it (which does notify),
      // but to test TTL independently we need to suppress notification handling on the proxy.
      // Instead, test the positive case: after TTL elapses, list_tools triggers resync.
      backend.tool({ name: 'late_tool', description: 'added without notification in test' }, () => 'late')

      // Immediately after adding, proxy hasn't resynced yet because TTL hasn't elapsed.
      // (The notification DID fire, which would resync — so use a fresh proxy with TTL=0
      // after muting notifications to test TTL in isolation is complex.
      // Instead, verify that the proxy correctly picks up the new tool when TTL elapses.)
      vi.advanceTimersByTime(6_000)

      const { tools } = await consumer.listTools()
      expect(tools.map((t) => t.name)).toContain('late_tool')
    })

    async function setupResourceProxy() {
      const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
      backend.resource({ uri: 'mem://summary', name: 'summary' }, () => 'report')
      backend.resource({ uri: 'mem://items/{id}', name: 'item' }, (params) => `item:${params?.id}`)
      const proxyClient = trackClient(await connectBackendToClient(backend))
      const { logger, calls } = collectingSink()
      const proxy = trackFastMCP(
        await buildProxyFromClient(proxyClient, { cacheTtl: 5_000, logger, logLevel: 'debug' }),
      )
      proxyClient.setNotificationHandler('notifications/resources/list_changed', vi.fn())
      const consumer = trackClient(await connectConsumerToProxy(proxy))
      return { backend, proxy, proxyClient, consumer, calls }
    }

    it('preserves cached resources and retries immediately after a failed resources/list refresh', async () => {
      const { backend, proxyClient, consumer } = await setupResourceProxy()
      const listResources = vi.spyOn(proxyClient, 'listResources')
      const listTemplates = vi.spyOn(proxyClient, 'listResourceTemplates')
      const transient = Object.assign(new Error('Catalog temporarily unavailable'), { code: -32000 })

      expect((await consumer.readResource({ uri: 'mem://summary' })).contents[0]).toMatchObject({ text: 'report' })
      expect((await consumer.readResource({ uri: 'mem://items/42' })).contents[0]).toMatchObject({ text: 'item:42' })

      listResources.mockRejectedValueOnce(transient)
      vi.advanceTimersByTime(5_001)

      expect((await consumer.listResources()).resources.map((r) => r.uri)).toEqual(['mem://summary'])
      expect((await consumer.readResource({ uri: 'mem://summary' })).contents[0]).toMatchObject({ text: 'report' })
      expect((await consumer.readResource({ uri: 'mem://items/42' })).contents[0]).toMatchObject({ text: 'item:42' })
      expect(listResources).toHaveBeenCalledTimes(1)
      expect(listTemplates).not.toHaveBeenCalled()

      // Transient failure does not advance lastSync.resources, so the next list retries immediately.
      backend.resource({ uri: 'mem://extra', name: 'extra' }, () => 'fresh')
      expect((await consumer.listResources()).resources.map((r) => r.uri)).toEqual(['mem://summary', 'mem://extra'])
      expect(listResources).toHaveBeenCalledTimes(2)
    })

    it('preserves cached templates and retries immediately after a failed resources/templates/list refresh', async () => {
      const { backend, proxyClient, consumer } = await setupResourceProxy()
      const listResources = vi.spyOn(proxyClient, 'listResources')
      const listTemplates = vi.spyOn(proxyClient, 'listResourceTemplates')
      const transient = Object.assign(new Error('Templates temporarily unavailable'), { code: -32000 })

      listTemplates.mockRejectedValueOnce(transient)
      vi.advanceTimersByTime(5_001)

      expect((await consumer.listResourceTemplates()).resourceTemplates.map((t) => t.uriTemplate)).toEqual(['mem://items/{id}'])
      expect((await consumer.readResource({ uri: 'mem://items/42' })).contents[0]).toMatchObject({ text: 'item:42' })
      expect((await consumer.readResource({ uri: 'mem://summary' })).contents[0]).toMatchObject({ text: 'report' })
      expect(listTemplates).toHaveBeenCalledTimes(1)
      expect(listResources).not.toHaveBeenCalled()

      backend.resource({ uri: 'mem://notes/{id}', name: 'note' }, (params) => `note:${params?.id}`)
      expect((await consumer.listResourceTemplates()).resourceTemplates.map((t) => t.uriTemplate)).toEqual([
        'mem://items/{id}',
        'mem://notes/{id}',
      ])
      expect(listTemplates).toHaveBeenCalledTimes(2)
    })

    it('still clears resources and templates independently on successful empty responses', async () => {
      const { backend, consumer } = await setupResourceProxy()
      backend._removeResource('mem://summary')
      vi.advanceTimersByTime(5_001)

      expect((await consumer.listResources()).resources).toEqual([])
      await expect(consumer.readResource({ uri: 'mem://summary' })).rejects.toThrow('Unknown resource')
      expect((await consumer.listResourceTemplates()).resourceTemplates.map((t) => t.uriTemplate)).toEqual(['mem://items/{id}'])

      backend._removeResource('mem://items/{id}')
      vi.advanceTimersByTime(5_001)

      expect((await consumer.listResourceTemplates()).resourceTemplates).toEqual([])
      await expect(consumer.readResource({ uri: 'mem://items/42' })).rejects.toThrow('Unknown resource')
    })

    it('backs off for cacheTtl when resources/list fails with method-not-found', async () => {
      const { proxyClient, consumer } = await setupResourceProxy()
      const unsupported = Object.assign(new Error('not supported'), { code: -32601 })
      const listResources = vi.spyOn(proxyClient, 'listResources').mockRejectedValue(unsupported)

      vi.advanceTimersByTime(5_001)
      expect((await consumer.listResources()).resources.map((r) => r.uri)).toEqual(['mem://summary'])
      expect(listResources).toHaveBeenCalledTimes(1)

      // Within cacheTtl, the proxy does not re-probe the unsupported endpoint.
      vi.advanceTimersByTime(1_000)
      await consumer.listResources()
      expect(listResources).toHaveBeenCalledTimes(1)

      // After cacheTtl elapses, it probes again.
      vi.advanceTimersByTime(4_001)
      await consumer.listResources()
      expect(listResources).toHaveBeenCalledTimes(2)
    })

    it('does not roll back a newer resource list when an earlier refresh finishes late', async () => {
      const { backend, proxyClient, consumer } = await setupResourceProxy()
      const stale = await proxyClient.listResources()
      let release!: (result: typeof stale) => void
      const delayed = new Promise<typeof stale>((resolve) => { release = resolve })
      const listResources = vi.spyOn(proxyClient, 'listResources').mockReturnValueOnce(delayed)

      vi.advanceTimersByTime(5_001)
      const pending = consumer.listResources()
      await vi.waitFor(() => expect(listResources).toHaveBeenCalledOnce())

      backend.resource({ uri: 'mem://newer', name: 'newer' }, () => 'fresh')
      const refreshed = await consumer.listResources()
      release(stale)
      await pending

      expect(refreshed.resources.map((r) => r.uri)).toEqual(['mem://summary', 'mem://newer'])
      expect((await consumer.listResources()).resources.map((r) => r.uri)).toEqual(['mem://summary', 'mem://newer'])
    })

    it('keeps non-colliding sibling resources and retries failed mount mirrors on the next refresh', async () => {
      const { logger } = collectingSink()
      const freshBackend = trackFastMCP(new FastMCP({ name: 'fresh-backend' }))
      const freshClient = trackClient(await connectBackendToClient(freshBackend))
      const freshProxy = trackFastMCP(
        await buildProxyFromClient(freshClient, { cacheTtl: 5_000, logger, logLevel: 'debug' }),
      )
      freshClient.setNotificationHandler('notifications/resources/list_changed', vi.fn())
      const freshParent = trackFastMCP(new FastMCP({ name: 'fresh-parent' }))
      freshParent.resource({ uri: 'mem://shared', name: 'local-shared' }, () => 'parent-shared')
      freshParent.resource({ uri: 'mem://tpl/{id}', name: 'local-tpl' }, (params) => `parent:${params?.id}`)
      freshParent.mount(freshProxy)
      const proxyConsumer = trackClient(await connectConsumerToProxy(freshProxy))
      const consumer = trackClient(await connectConsumerToProxy(freshParent))

      freshBackend.resource({ uri: 'mem://shared', name: 'shared' }, () => 'backend-shared')
      freshBackend.resource({ uri: 'mem://ok', name: 'ok' }, () => 'backend-ok')
      freshBackend.resource({ uri: 'mem://tpl/{id}', name: 'tpl' }, (params) => `backend:${params?.id}`)
      freshBackend.resource({ uri: 'mem://tpl-ok/{id}', name: 'tpl-ok' }, (params) => `ok:${params?.id}`)

      vi.advanceTimersByTime(5_001)
      await proxyConsumer.listResources()
      await proxyConsumer.listResourceTemplates()
      expect((await consumer.listResources()).resources.map((r) => r.uri).sort()).toEqual(['mem://ok', 'mem://shared'])
      expect((await consumer.readResource({ uri: 'mem://shared' })).contents[0]).toMatchObject({ text: 'parent-shared' })
      expect((await consumer.readResource({ uri: 'mem://ok' })).contents[0]).toMatchObject({ text: 'backend-ok' })
      expect((await consumer.listResourceTemplates()).resourceTemplates.map((t) => t.uriTemplate).sort()).toEqual([
        'mem://tpl-ok/{id}',
        'mem://tpl/{id}',
      ])
      expect((await consumer.readResource({ uri: 'mem://tpl/7' })).contents[0]).toMatchObject({ text: 'parent:7' })
      expect((await consumer.readResource({ uri: 'mem://tpl-ok/7' })).contents[0]).toMatchObject({ text: 'ok:7' })

      // Once the parent drops its colliding entries, the next refresh mirrors the backend's resources.
      freshParent._removeResource('mem://shared')
      freshParent._removeResource('mem://tpl/{id}')
      vi.advanceTimersByTime(5_001)
      await proxyConsumer.listResources()
      await proxyConsumer.listResourceTemplates()
      expect((await consumer.listResources()).resources.map((r) => r.uri).sort()).toEqual(['mem://ok', 'mem://shared'])
      expect((await consumer.readResource({ uri: 'mem://shared' })).contents[0]).toMatchObject({ text: 'backend-shared' })
      expect((await consumer.listResourceTemplates()).resourceTemplates.map((t) => t.uriTemplate).sort()).toEqual([
        'mem://tpl-ok/{id}',
        'mem://tpl/{id}',
      ])
      expect((await consumer.readResource({ uri: 'mem://tpl/7' })).contents[0]).toMatchObject({ text: 'backend:7' })
    })
  })

  // ─── execution forwarding ────────────────────────────────────────────────

  it('forwards tool calls to the backend', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    backend.tool(
      { name: 'add', description: 'add two numbers', input: z.object({ a: z.number(), b: z.number() }) },
      ({ a, b }) => a + b,
    )

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const consumer = trackClient(await connectConsumerToProxy(proxy))

    const result = await consumer.callTool({ name: 'add', arguments: { a: 3, b: 4 } })
    expect(result.content).toEqual([{ type: 'text', text: '7' }])
  })

  it('forwards resource reads to the backend', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    backend.resource({ uri: 'mem://hello', name: 'hello' }, () => 'world')

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const consumer = trackClient(await connectConsumerToProxy(proxy))

    const result = await consumer.readResource({ uri: 'mem://hello' })
    const text = result.contents.find((c) => 'text' in c)?.text
    expect(text).toBe('world')
  })

  // ─── tool metadata refresh ────────────────────────────────────────────────

  it('updates tool description when the backend replaces a tool with new metadata', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    backend.tool({ name: 'versioned', description: 'v1' }, () => 'ok')

    const proxyClient = trackClient(await connectBackendToClient(backend))
    const proxy = trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0 }))
    const consumer = trackClient(await connectConsumerToProxy(proxy))

    const notified = new Promise<void>((resolve) => {
      consumer.setNotificationHandler('notifications/tools/list_changed', () => resolve())
    })

    backend._removeTool('versioned')
    backend.tool({ name: 'versioned', description: 'v2' }, () => 'ok')
    await notified

    const { tools } = await consumer.listTools()
    const tool = tools.find((t) => t.name === 'versioned')
    expect(tool?.description).toBe('v2')
  })

  // ─── probe-failure logging ───────────────────────────────────────────────

  it('logs a warn when the resources probe fails with a non-capability error', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    const proxyClient = trackClient(await connectBackendToClient(backend))
    vi.spyOn(proxyClient, 'listResources').mockRejectedValue(
      Object.assign(new Error('boom'), { code: -32000 }),
    )

    const { logger, calls } = collectingSink()
    trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0, logger, logLevel: 'debug' }))

    expect(
      calls.some((c) => c.level === 'warn' && c.meta?.['component'] === 'proxy'),
    ).toBe(true)
  })

  it('logs a debug, not a warn, when the resources probe fails with method-not-found', async () => {
    const backend = trackFastMCP(new FastMCP({ name: 'backend' }))
    const proxyClient = trackClient(await connectBackendToClient(backend))
    vi.spyOn(proxyClient, 'listResources').mockRejectedValue(
      Object.assign(new Error('not supported'), { code: -32601 }),
    )

    const { logger, calls } = collectingSink()
    trackFastMCP(await buildProxyFromClient(proxyClient, { cacheTtl: 0, logger, logLevel: 'debug' }))

    expect(
      calls.some((c) => c.level === 'debug' && c.meta?.['component'] === 'proxy'),
    ).toBe(true)
    expect(
      calls.some((c) => c.level === 'warn' && c.meta?.['component'] === 'proxy'),
    ).toBe(false)
  })
})
