/**
 * HTTP execution for generated components.
 *
 * Port of Python FastMCP's `OpenAPITool.run` / `OpenAPIResource.read`
 * (`fastmcp.server.providers.openapi.components`): bare fetch with a timeout,
 * Python-compatible error messages (they surface as tool errors, so clients
 * may match on them), JSON responses as structuredContent with the
 * `x-fastmcp-wrap-result` unwrap applied, non-JSON as text.
 */

import { ToolResult } from '../tool'
import { ResourceResult } from '../resource'
import type { HTTPRoute, JsonSchema } from './types'
import { buildRequest, missingPathArguments } from './director'
import { declaresPlainText, isPlainText } from './schemas'
import { isPlainObject, truthy } from './internal'
import type { ResolvedLogger } from '../logger'

export const DEFAULT_TIMEOUT_MS = 30_000

/** HTTP client configuration for a generated OpenAPI server. */
export interface OpenAPIClientOptions {
  /**
   * Base URL for requests. Defaults to the spec's first `servers` entry
   * (with server variables filled from their defaults). Required when the
   * spec has no absolute server URL.
   */
  baseUrl?: string
  /** Default headers sent on every request. Request-specific headers win. */
  headers?: Record<string, string>
  /** Async header provider, resolved per request (e.g. a token refresher). */
  auth?: { getHeaders(): Promise<Record<string, string>> }
  /** Custom fetch implementation. Defaults to the global fetch. */
  fetch?: typeof globalThis.fetch
  /** Per-request timeout in milliseconds. Default 30 000. */
  timeoutMs?: number
}

/** @internal Resolved client with all defaults applied. */
export interface ResolvedClient {
  baseUrl: string
  headers: Record<string, string>
  auth?: { getHeaders(): Promise<Record<string, string>> }
  fetch: typeof globalThis.fetch
  timeoutMs: number
  allowPathSlashes: boolean
}

/** Substitute server variables with their defaults: `{region}` → `us-east-1`. */
function fillServerVariables(url: string, variables: unknown): string {
  if (!isPlainObject(variables)) return url
  let filled = url
  for (const [name, variable] of Object.entries(variables)) {
    const fallback = isPlainObject(variable) ? variable.default : undefined
    filled = filled.split(`{${name}}`).join(typeof fallback === 'string' ? fallback : '')
  }
  return filled
}

/** @internal Resolve client options against the spec's servers entry. */
export function resolveClient(
  options: OpenAPIClientOptions,
  spec: Record<string, unknown>,
  allowPathSlashes: boolean,
): ResolvedClient {
  let baseUrl = options.baseUrl
  if (baseUrl === undefined) {
    const servers = spec.servers
    const first = Array.isArray(servers) ? servers[0] : undefined
    const serverUrl = isPlainObject(first) && typeof first.url === 'string' ? first.url : undefined
    if (serverUrl === undefined) {
      throw new Error(
        "No server URL found in OpenAPI spec. Either add a 'servers' entry to the " +
          'spec or provide client.baseUrl explicitly.',
      )
    }
    baseUrl = fillServerVariables(serverUrl, first?.variables)
  }
  try {
    new URL(baseUrl)
  } catch {
    throw new Error(
      `OpenAPI base URL must be absolute, got '${baseUrl}'. Provide client.baseUrl explicitly.`,
    )
  }

  return {
    baseUrl,
    headers: options.headers ?? {},
    ...(options.auth !== undefined ? { auth: options.auth } : {}),
    fetch: options.fetch ?? globalThis.fetch,
    timeoutMs: options.timeoutMs ?? DEFAULT_TIMEOUT_MS,
    allowPathSlashes,
  }
}

function isTimeoutError(error: unknown): boolean {
  return (
    error instanceof Error &&
    (error.name === 'TimeoutError' || error.name === 'AbortError')
  )
}

/** Add the request's cookies to the client's, replacing only the same names. */
function mergeCookies(configured: string, requested: string): string {
  const nameOf = (pair: string) => pair.split('=', 1)[0].trim()
  const names = new Set(requested.split(';').map(nameOf))
  const kept = configured.split(';').filter((pair) => pair.trim() && !names.has(nameOf(pair)))
  return [...kept.map((pair) => pair.trim()), requested].join('; ')
}

async function sendRequest(
  client: ResolvedClient,
  route: HTTPRoute,
  args: Record<string, unknown>,
  logger?: ResolvedLogger,
): Promise<Response> {
  let url: string
  let init: RequestInit
  try {
    const directed = buildRequest(route, args, client.baseUrl, logger, client.allowPathSlashes)
    const authHeaders = client.auth ? await client.auth.getHeaders() : {}
    // Client defaults merge under auth headers; directed headers win over
    // both. HTTP header names are case-insensitive, so merge on lowercase
    // keys — otherwise a parameter named X-Trace would ride ALONGSIDE a
    // default x-trace instead of replacing it.
    const headers: Record<string, string> = {}
    for (const source of [client.headers, authHeaders, directed.headers]) {
      for (const [name, value] of Object.entries(source)) {
        const key = name.toLowerCase()
        headers[key] =
          source === directed.headers && key === 'cookie' && headers.cookie
            ? mergeCookies(headers.cookie, value)
            : value
      }
    }
    url = directed.url
    init = {
      method: directed.method,
      headers,
      ...(directed.body !== undefined ? { body: directed.body } : {}),
      signal: AbortSignal.timeout(client.timeoutMs),
    }
  } catch (error) {
    const e = error as Error
    throw new Error(
      `Error building request for ${route.method.toUpperCase()} ${route.path}: ${e.name}: ${e.message}`,
    )
  }

  let response: Response
  try {
    response = await client.fetch(url, init)
  } catch (error) {
    if (isTimeoutError(error)) {
      throw new Error(`HTTP request timed out (${(error as Error).name})`)
    }
    const e = error as Error
    throw new Error(`Request error (${e.name}): ${e.message}`)
  }

  if (!response.ok) {
    let message = `HTTP error ${response.status}: ${response.statusText}`
    const text = await response.text().catch(() => '')
    if (text) message += ` - ${text}`
    throw new Error(message)
  }

  return response
}

/** Execute a tool call: send the HTTP request and convert the response. */
export async function runToolRequest(
  client: ResolvedClient,
  route: HTTPRoute,
  args: Record<string, unknown>,
  outputSchema: JsonSchema | null | undefined,
  logger?: ResolvedLogger,
): Promise<ToolResult> {
  // Without a path value there is no URL to send. That is the caller's
  // mistake, so report it by argument name, before any request goes out.
  const missing = missingPathArguments(route, args)
  if (missing.length > 0) {
    throw new Error(`Missing required arguments: ${missing.join(', ')}`)
  }
  const response = await sendRequest(client, route, args, logger)
  const text = await response.text()

  let result: unknown
  try {
    result = JSON.parse(text)
  } catch {
    logger?.debug('openapi response was not JSON; returning raw text', { component: 'openapi' })
    // Not JSON: return the raw text.
    return new ToolResult({ content: [{ type: 'text', text }] })
  }

  const textRoute = !outputSchema && declaresPlainText(Object.values(route.responses)[0])
  const isObject = isPlainObject(result)
  const isScalar = !isObject && !Array.isArray(result)
  if (textRoute && isScalar && isPlainText(response.headers.get('content-type'))) {
    return new ToolResult({ content: [{ type: 'text', text }] })
  }

  const structured =
    textRoute || !isObject || truthy(outputSchema?.['x-fastmcp-wrap-result']) ? { result } : result
  return new ToolResult({
    content: [{ type: 'text', text: JSON.stringify(structured) }],
    structuredContent: structured,
    ...(textRoute ? { _meta: { fastmcp: { wrap_result: true } } } : {}),
  })
}

const TEXT_MEDIA_TYPES = new Set([
  'application/xml',
  'application/yaml',
  'application/x-yaml',
  'application/javascript',
  'application/x-ndjson',
])

/** Whether a media type names text content. SVG stays binary, like other images. */
function isTextMediaType(mediaType: string): boolean {
  if (mediaType.startsWith('image/')) return false
  return (
    mediaType.startsWith('text/') ||
    TEXT_MEDIA_TYPES.has(mediaType) ||
    mediaType.endsWith('+xml') ||
    mediaType.endsWith('+yaml')
  )
}

/**
 * Decode a text body with its declared charset (UTF-8 by default). Returns
 * undefined when the bytes do not decode, so the caller keeps them as a blob.
 */
function decodeTextBody(bytes: Buffer, contentType: string): string | undefined {
  if (bytes.length === 0) return ''
  const charset = /;\s*charset\s*=\s*"?([^";\s]+)"?/.exec(contentType)?.[1] ?? 'utf-8'
  try {
    return new TextDecoder(charset, { fatal: true }).decode(bytes)
  } catch {
    return undefined
  }
}

/** Execute a resource read: send the HTTP request and convert the response. */
export async function readResourceRequest(
  client: ResolvedClient,
  route: HTTPRoute,
  args: Record<string, unknown>,
  uri: string,
  mimeType: string,
  logger?: ResolvedLogger,
): Promise<ResourceResult> {
  const response = await sendRequest(client, route, args, logger)
  const contentType = (response.headers.get('content-type') ?? '').toLowerCase()
  const mediaType = contentType.split(';')[0].trim()

  // RFC 6839: a `+json` suffix marks a JSON media type, so a vendor type like
  // application/vnd.api+json is structured JSON, not an opaque binary blob.
  if (mediaType === 'application/json' || mediaType.endsWith('+json')) {
    const body = await response.text()
    // FastAPI can send a JSON content type on an empty 204 response.
    const text = response.status === 204 && body === '' ? '' : JSON.stringify(JSON.parse(body))
    return new ResourceResult([{ uri, mimeType: mediaType, text }])
  }
  if (contentType.includes('text/') || contentType.includes('application/xml')) {
    return new ResourceResult([{ uri, mimeType, text: await response.text() }])
  }
  const bytes = Buffer.from(await response.arrayBuffer())
  // Other text types (YAML, +xml, NDJSON) are text only when they decode cleanly.
  const text = isTextMediaType(mediaType) ? decodeTextBody(bytes, contentType) : undefined
  if (text !== undefined) {
    return new ResourceResult([{ uri, mimeType, text }])
  }
  return new ResourceResult([{ uri, mimeType, blob: bytes.toString('base64') }])
}
