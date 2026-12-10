import { afterAll, afterEach, beforeAll, describe, expect, it } from 'vitest'
import { SpanKind, SpanStatusCode, context, propagation, trace } from '@opentelemetry/api'
import { AsyncLocalStorageContextManager } from '@opentelemetry/context-async-hooks'
import { W3CTraceContextPropagator } from '@opentelemetry/core'
import { InMemorySpanExporter, SimpleSpanProcessor, TracerProvider } from '@opentelemetry/sdk-trace'
import { FastMCP } from 'fastmcp-ts/server'
import type { AuthInfo } from 'fastmcp-ts/server'

const exporter = new InMemorySpanExporter()
const provider = new TracerProvider({ spanProcessors: [new SimpleSpanProcessor({ exporter })] })

beforeAll(() => {
  context.setGlobalContextManager(new AsyncLocalStorageContextManager().enable())
  trace.setGlobalTracerProvider(provider)
  propagation.setGlobalPropagator(new W3CTraceContextPropagator())
})

afterEach(() => {
  exporter.reset()
})

afterAll(() => {
  trace.disable()
  context.disable()
  propagation.disable()
})

function send(server: FastMCP, method: string, params: Record<string, unknown>, authInfo?: AuthInfo): Promise<Response> {
  const request = new Request('https://example.test/mcp', {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      Accept: 'application/json, text/event-stream',
      'MCP-Protocol-Version': '2025-06-18',
    },
    body: JSON.stringify({ jsonrpc: '2.0', id: 1, method, params }),
  })
  return server.fetch(request, authInfo ? { authInfo } : undefined)
}

function callTool(server: FastMCP, name: string, authInfo?: AuthInfo): Promise<Response> {
  return send(server, 'tools/call', { name, arguments: {} }, authInfo)
}

async function finishedSpan(name: string) {
  await provider.forceFlush()
  const span = exporter.getFinishedSpans().find((s) => s.name === name)
  if (!span) throw new Error(`no finished span named "${name}"`)
  return span
}

describe('OpenTelemetry server spans', () => {
  it('records a tool call with the tool and the caller', async () => {
    const server = new FastMCP({ name: 'telemetry-test' })
    server.tool({ name: 'ping', description: 'Return pong' }, () => 'pong')

    await (await callTool(server, 'ping', { token: 't', clientId: 'actor-1', scopes: [] })).text()

    const span = await finishedSpan('tools/call ping')
    expect(span.kind).toBe(SpanKind.SERVER)
    expect(span.attributes).toMatchObject({
      'mcp.method.name': 'tools/call',
      'gen_ai.operation.name': 'execute_tool',
      'gen_ai.tool.name': 'ping',
      'jsonrpc.request.id': '1',
      'mcp.protocol.version': '2025-06-18',
      'network.protocol.name': 'http',
      'enduser.id': 'actor-1',
    })
    expect(span.status.code).toBe(SpanStatusCode.UNSET)
  })

  it('marks a tool that throws as a tool error and keeps its exception', async () => {
    const server = new FastMCP({ name: 'telemetry-test' })
    server.tool({ name: 'fail', description: 'Always throws' }, () => {
      throw new Error('boom')
    })

    await (await callTool(server, 'fail')).text()

    const span = await finishedSpan('tools/call fail')
    expect(span.attributes['error.type']).toBe('tool_error')
    expect(span.status.code).toBe(SpanStatusCode.ERROR)
    expect(span.events).toMatchObject([{ name: 'exception', attributes: { 'exception.message': 'boom' } }])
  })

  it('names an unknown tool call by its method alone and does not mark it as a server error', async () => {
    const server = new FastMCP({ name: 'telemetry-test' })

    await (await callTool(server, 'missing')).text()

    const span = await finishedSpan('tools/call')
    expect(span.attributes['rpc.response.status_code']).toBe('-32602')
    expect(span.attributes['error.type']).toBeUndefined()
    expect(span.status.code).toBe(SpanStatusCode.UNSET)
  })

  it('records a handler failure as an internal error', async () => {
    const server = new FastMCP({ name: 'telemetry-test' })
    server.resource({ uri: 'memo://broken', name: 'broken' }, () => {
      throw new Error('disk on fire')
    })

    const body = await (await send(server, 'resources/read', { uri: 'memo://broken' })).text()

    expect(body).toContain('-32603')
    const span = await finishedSpan('resources/read')
    expect(span.attributes).toMatchObject({ 'error.type': '-32603', 'rpc.response.status_code': '-32603' })
    expect(span.status).toMatchObject({ code: SpanStatusCode.ERROR, message: 'disk on fire' })
    expect(span.events.map((e) => e.name)).toEqual(['exception'])
  })

  it('records the resource a read targets', async () => {
    const server = new FastMCP({ name: 'telemetry-test' })
    server.resource({ uri: 'memo://greeting', name: 'greeting' }, () => 'Hello')

    await (await send(server, 'resources/read', { uri: 'memo://greeting' })).text()

    const span = await finishedSpan('resources/read')
    expect(span.attributes).toMatchObject({ 'mcp.method.name': 'resources/read', 'mcp.resource.uri': 'memo://greeting' })
  })

  it('nests the request span under the caller active span', async () => {
    const server = new FastMCP({ name: 'telemetry-test' })
    server.tool({ name: 'ping', description: 'Return pong' }, () => 'pong')

    await trace.getTracer('test').startActiveSpan('POST /mcp', async (httpSpan) => {
      await (await callTool(server, 'ping')).text()
      httpSpan.end()
    })

    const httpSpan = await finishedSpan('POST /mcp')
    const toolSpan = await finishedSpan('tools/call ping')
    expect(toolSpan.spanContext().traceId).toBe(httpSpan.spanContext().traceId)
    expect(toolSpan.parentSpanContext?.spanId).toBe(httpSpan.spanContext().spanId)
  })

  it('continues the trace context the client sends in _meta and links the caller span', async () => {
    const server = new FastMCP({ name: 'telemetry-test' })
    server.tool({ name: 'ping', description: 'Return pong' }, () => 'pong')
    const clientTraceId = '0af7651916cd43dd8448eb211c80319c'
    const clientSpanId = 'b7ad6b7169203331'

    await trace.getTracer('test').startActiveSpan('POST /mcp', async (httpSpan) => {
      const traceparent = `00-${clientTraceId}-${clientSpanId}-01`
      await (await send(server, 'tools/call', { name: 'ping', arguments: {}, _meta: { traceparent } })).text()
      httpSpan.end()
    })

    const httpSpan = await finishedSpan('POST /mcp')
    const toolSpan = await finishedSpan('tools/call ping')
    expect(toolSpan.spanContext().traceId).toBe(clientTraceId)
    expect(toolSpan.parentSpanContext?.spanId).toBe(clientSpanId)
    expect(toolSpan.links.map((link) => link.context.spanId)).toEqual([httpSpan.spanContext().spanId])
  })
})
