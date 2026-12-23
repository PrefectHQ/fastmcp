import type { AuthCheck } from './auth/authorization'
import type { ResourceUiMeta } from './apps/types'
import { isInputRequiredResult, assertInputRequestsAllowedStateless } from './mrtr'
import type { InputRequiredResult } from './mrtr'
import type { CompleteCallback } from './completion'

export interface ResourceAnnotations {
  /** Intended audience(s) — 'user', 'assistant', or both. */
  audience?: Array<'user' | 'assistant'>
  /** Importance hint from 0 (least) to 1 (most). */
  priority?: number
  /** ISO 8601 timestamp of last modification. */
  lastModified?: string
}

export interface ResourceConfig {
  /** Static URI (e.g. `file://readme`) or RFC 6570 template (e.g. `user://{id}`). */
  uri: string
  /** Programmatic identifier. Defaults to the uri. */
  name?: string
  /** Human-readable display name shown in UIs. Defaults to `name`. */
  title?: string
  description?: string
  /** MIME type of the resource content. Defaults to 'text/plain' for strings, 'application/octet-stream' for binary. */
  mimeType?: string
  /**
   * Size of the resource content in bytes, if known.
   * Only meaningful for static resources; ignored for URI templates.
   */
  size?: number
  /** Behavioral hints for clients. */
  annotations?: ResourceAnnotations
  /** Execution timeout in milliseconds. No timeout by default. */
  timeout?: number
  /** When true the resource is hidden from list responses and cannot be read. */
  disabled?: boolean
  /** Arbitrary tags for server-side filtering. */
  tags?: string[]
  auth?: AuthCheck
  /** Apps extension metadata. Included as `_meta.ui` on resources/list entries and on every resources/read content item for UI-capable clients. */
  ui?: ResourceUiMeta
  /**
   * Autocompletion callbacks for this resource template's RFC 6570 variables,
   * keyed by variable name. Only meaningful for URI templates. When set, a
   * `completion/complete` request for
   * `{ ref: { type: 'ref/resource', uri: <this template> }, argument: { name, value } }`
   * routes to `complete[name]`.
   */
  complete?: Record<string, CompleteCallback>
}

/**
 * Escape hatch for full control over resource response content.
 * Return this from a resource handler to specify content directly.
 */
export class ResourceResult {
  constructor(
    readonly contents: Array<{
      uri: string
      mimeType?: string
      text?: string
      blob?: string
      _meta?: Record<string, unknown>
    }>,
  ) {}
}

type ResourceContent =
  | { uri: string; mimeType?: string; text: string; _meta?: Record<string, unknown> }
  | { uri: string; mimeType?: string; blob: string; _meta?: Record<string, unknown> }

/**
 * Converts a resource handler's return value into the MCP ReadResourceResult shape.
 *
 * - string              → text content
 * - Buffer / Uint8Array → base64 blob content
 * - object / array      → JSON-serialised text with mimeType application/json
 * - ResourceResult      → passthrough
 * - null / undefined    → empty text content
 */
export function convertResourceResult(
  value: unknown,
  uri: string,
  mimeType?: string,
  stateless?: boolean,
): { contents: ResourceContent[] } | InputRequiredResult {
  // Multi-round-trip escape hatch (protocol revision 2026-07-28) — see tool.ts's
  // convertResult for the same pattern applied to tools/call, including why
  // `stateless` is a per-call parameter rather than read off an instance field.
  if (isInputRequiredResult(value)) {
    assertInputRequestsAllowedStateless(value, stateless)
    return value
  }
  if (value instanceof ResourceResult) {
    return { contents: value.contents as ResourceContent[] }
  }
  if (value instanceof Buffer || value instanceof Uint8Array) {
    return {
      contents: [
        {
          uri,
          mimeType: mimeType ?? 'application/octet-stream',
          blob: Buffer.from(value).toString('base64'),
        },
      ],
    }
  }
  if (value === null || value === undefined) {
    return { contents: [{ uri, mimeType: mimeType ?? 'text/plain', text: '' }] }
  }
  if (typeof value === 'object') {
    return {
      contents: [{ uri, mimeType: mimeType ?? 'application/json', text: JSON.stringify(value) }],
    }
  }
  // string, number, boolean
  return { contents: [{ uri, mimeType: mimeType ?? 'text/plain', text: String(value) }] }
}

/**
 * Attaches the resource's declared `ui` config to every content item as
 * `_meta.ui`, mirroring the resources/list gating. SEP-1865 hosts build the
 * sandboxed iframe's CSP from the resources/read response, so the metadata
 * must ride on the read contents, not only on list entries.
 *
 * No-op when the resource declares no `ui`, the UI gate is closed (see
 * `shouldServeUi`), or the result is an InputRequiredResult. A handler-provided
 * `_meta` (via ResourceResult) wins key-by-key; an explicit `_meta.ui`
 * overrides the declared config for that item.
 */
export function attachResourceUiMeta(
  result: { contents: ResourceContent[] } | InputRequiredResult,
  ui: ResourceUiMeta | undefined,
  uiCapable: boolean,
): { contents: ResourceContent[] } | InputRequiredResult {
  if (!ui || !uiCapable || isInputRequiredResult(result)) return result
  return {
    contents: result.contents.map((c) => ({ ...c, _meta: { ui, ...c._meta } })),
  }
}

/** Returns true if the URI string contains RFC 6570 template expressions. */
export function isUriTemplate(uri: string): boolean {
  return uri.includes('{')
}

/**
 * Matches a concrete URI against an RFC 6570 URI template and returns the
 * extracted parameter values, or null if the URI does not match the template.
 *
 * Supports:
 *   - Simple path params:   {id}    → matches a single path segment
 *   - Wildcard path params: {path*} → matches multiple segments (including '/')
 *   - Query params:         {?q,lang} and {&page} → extracted from the query string
 *   - A literal query:      search://items?q={q} → {q} is that key's value, and a
 *                           later {&page} matches only its declared keys
 */
export function matchTemplate(
  uriTemplate: string,
  uri: string,
): Record<string, string> | null {
  // An unencoded '#' starts a fragment, which only a template that declares
  // one matches. A literal '#' in a path segment is percent-encoded as '%23'.
  const hIdx = uri.indexOf('#')
  const fragment = hIdx >= 0 && uriTemplate.includes('#') ? uri.slice(hIdx) : ''
  const uriNoFragment = hIdx >= 0 ? uri.slice(0, hIdx) : uri
  // A template that writes '?' as literal text (search://items?q={q}) carries
  // its query in the pattern, so the URI's query is matched, not split off.
  // Only text before the template's fragment counts: a '?' after '#' is
  // part of the fragment.
  const templateNoFragment = uriTemplate.split('#')[0]
  const hasLiteralQuery =
    (templateNoFragment.match(/\?/g) ?? []).length >
    (templateNoFragment.match(/\{\?/g) ?? []).length
  const qIdx = hasLiteralQuery ? -1 : uriNoFragment.indexOf('?')
  const baseUri = (qIdx >= 0 ? uriNoFragment.slice(0, qIdx) : uriNoFragment) + fragment
  let queryString = qIdx >= 0 ? uriNoFragment.slice(qIdx + 1) : ''

  // Pull out query param names from {?...} and {&...} expressions and strip them from the template.
  // With a literal query, {&...} stays in place and matches '&key=value' pairs.
  const queryParamNames: string[] = []
  const baseTemplate = uriTemplate.replace(/\{[?&][^}]+\}/g, (match) => {
    match
      .slice(2, -1)
      .split(',')
      .map((s) => s.trim())
      .forEach((n) => queryParamNames.push(n))
    return hasLiteralQuery && match[1] === '&' ? match : ''
  })

  // Build a regex from the base template, collecting path param names
  // (null marks a {&...} continuation group)
  const escape = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const names: (string | null)[] = []
  const segments = baseTemplate.split(/(\{[^}]+\})/g)
  let pattern = '^'
  let inQuery = false
  for (const seg of segments) {
    if (seg.startsWith('{') && seg.endsWith('}')) {
      const inner = seg.slice(1, -1)
      if (inner.startsWith('&')) {
        const keys = inner
          .slice(1)
          .split(',')
          .map((s) => escape(s.trim().replace(/\*$/, '')))
        names.push(null)
        pattern += `((?:&(?:${keys.join('|')})=[^&#]*)*)`
      } else if (inner.endsWith('*')) {
        names.push(inner.slice(0, -1))
        pattern += inQuery ? '([^&#]*)' : '(.+)'
      } else {
        names.push(inner)
        // Past a literal '?', a value may be empty and ends at '&' or '#'
        pattern += inQuery ? '([^&#]*)' : '([^/?]+)'
      }
    } else if (seg) {
      // Escape regex metacharacters in literal parts
      pattern += escape(seg)
      if (seg.includes('#')) inQuery = false
      else if (hasLiteralQuery && seg.includes('?')) inQuery = true
    }
  }
  pattern += '$'

  const pathMatch = baseUri.match(new RegExp(pattern))
  if (!pathMatch) return null

  const params: Record<string, string> = {}
  const continuations: string[] = []
  names.forEach((name, i) => {
    const value = pathMatch[i + 1]
    if (name === null) {
      if (value) continuations.push(value.slice(1))
    } else {
      params[name] = decodeURIComponent(value)
    }
  })
  if (hasLiteralQuery) queryString = continuations.join('&')

  // Extract query parameters
  if (queryParamNames.length > 0 && queryString) {
    const sp = new URLSearchParams(queryString)
    for (const name of queryParamNames) {
      const val = sp.get(name)
      if (val !== null) params[name] = val
    }
  }

  return params
}
