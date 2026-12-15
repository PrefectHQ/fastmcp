import { SpanKind, SpanStatusCode, context, propagation, trace, type Attributes, type Span } from '@opentelemetry/api'
import { PROTOCOL_VERSION_META_KEY, ProtocolError, ProtocolErrorCode, Server } from '@modelcontextprotocol/server'
import type { CallToolResult, JSONRPCRequest, Result, ServerContext } from '@modelcontextprotocol/server'

type RequestHandler = (request: JSONRPCRequest, ctx: ServerContext) => Promise<Result>

const CALLER_ERROR_CODES = new Set<number>([
  ProtocolErrorCode.ParseError,
  ProtocolErrorCode.InvalidRequest,
  ProtocolErrorCode.MethodNotFound,
  ProtocolErrorCode.InvalidParams,
  ProtocolErrorCode.ResourceNotFound,
])

export class TracedServer extends Server {
  protected override _wrapHandler(method: string, handler: RequestHandler): RequestHandler {
    const validated = super._wrapHandler(method, handler)
    return (request, ctx) => {
      const target = namedTarget(method, request)
      const ambient = context.active()
      const parent = propagation.extract(ambient, ctx.mcpReq._meta ?? {})
      const ambientSpan = trace.getSpanContext(ambient)
      const links = parent !== ambient && ambientSpan ? [{ context: ambientSpan }] : []
      // Looked up per request: a tracer taken at import time stays a no-op when the app
      // registers its provider later through another copy of @opentelemetry/api.
      return trace.getTracer('@prefecthq/fastmcp-ts').startActiveSpan(
        target ? `${method} ${target}` : method,
        { kind: SpanKind.SERVER, attributes: requestAttributes(method, request, ctx, target), links },
        parent,
        async (span) => {
          try {
            const result = await validated(request, ctx)
            if (method === 'tools/call' && result.isError === true) {
              span.setAttribute('error.type', 'tool_error')
              span.setStatus({ code: SpanStatusCode.ERROR })
            }
            return result
          } catch (error) {
            recordError(span, error)
            // The client chose this name and the server rejected it, so it must not shape the span name.
            if (target && error instanceof ProtocolError && error.code === ProtocolErrorCode.InvalidParams) {
              span.updateName(method)
            }
            throw error
          } finally {
            span.end()
          }
        },
      )
    }
  }
}

/** Turns a tool's failure into the error result the client sees, keeping the exception on the request's span. */
export function toolErrorResult(err: unknown): CallToolResult {
  trace.getActiveSpan()?.recordException(err instanceof Error ? err : String(err))
  return { content: [{ type: 'text', text: err instanceof Error ? err.message : String(err) }], isError: true }
}

function namedTarget(method: string, request: JSONRPCRequest): string | undefined {
  if (method !== 'tools/call' && method !== 'prompts/get') return undefined
  const name = request.params?.name
  return typeof name === 'string' ? name : undefined
}

function requestAttributes(
  method: string,
  request: JSONRPCRequest,
  ctx: ServerContext,
  target: string | undefined,
): Attributes {
  const uri = request.params?.uri
  const protocolVersion =
    ctx.mcpReq._meta?.[PROTOCOL_VERSION_META_KEY] ?? ctx.http?.req?.headers.get('mcp-protocol-version')
  const userId = ctx.http?.authInfo?.clientId
  return {
    'mcp.method.name': method,
    'jsonrpc.request.id': String(request.id),
    ...(method === 'tools/call' && { 'gen_ai.operation.name': 'execute_tool', ...(target && { 'gen_ai.tool.name': target }) }),
    ...(method === 'prompts/get' && target && { 'gen_ai.prompt.name': target }),
    ...(method.startsWith('resources/') && typeof uri === 'string' && { 'mcp.resource.uri': uri }),
    ...(typeof protocolVersion === 'string' && { 'mcp.protocol.version': protocolVersion }),
    ...(ctx.http && { 'network.protocol.name': 'http', 'network.transport': 'tcp' }),
    ...(userId && { 'enduser.id': userId }),
    ...(ctx.sessionId && { 'mcp.session.id': ctx.sessionId }),
  }
}

function recordError(span: Span, error: unknown): void {
  const code = error instanceof ProtocolError ? error.code : ProtocolErrorCode.InternalError
  span.setAttribute('rpc.response.status_code', String(code))
  if (CALLER_ERROR_CODES.has(code)) return
  span.setAttribute('error.type', String(code))
  span.setStatus({ code: SpanStatusCode.ERROR, message: error instanceof Error ? error.message : String(error) })
  if (!(error instanceof ProtocolError) && error instanceof Error) span.recordException(error)
}
