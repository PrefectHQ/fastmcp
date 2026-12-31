/**
 * Request building: flat MCP tool arguments → a concrete HTTP request.
 *
 * Port of Python FastMCP's `fastmcp.utilities.openapi.director`
 * (RequestDirector). Handles un-flattening via the parameter map, OpenAPI
 * query style/explode serialization, strict path-parameter percent-encoding
 * (everything encoded, plus `.` → `%2E`), and request-body dispatch on the
 * FIRST declared content type.
 */

import type { HTTPRoute, JsonSchema, ParameterInfo, ParameterMapping } from './types'
import { isJsonMediaType, isPlainObject, truthy, warn } from './internal'
import { combineSchemasAndMapParams } from './schemas'
import type { ResolvedLogger } from '../logger'

/** A fully built HTTP request, ready to hand to fetch. */
export interface DirectedRequest {
  method: string
  /** Absolute URL including any query string. */
  url: string
  headers: Record<string, string>
  body?: string | URLSearchParams | FormData
}

/**
 * Query-string representation of a scalar. Booleans are lowercased to match
 * JSON/OpenAPI conventions (true/false).
 */
function queryScalarToStr(value: unknown): string {
  if (typeof value === 'boolean') return value ? 'true' : 'false'
  return String(value)
}

/** JSON in ASCII only, because `fetch` rejects header values with other characters. */
function jsonHeaderValue(value: unknown): string {
  return JSON.stringify(value).replace(
    /[\u007f-\uffff]/g,
    (char) => `\\u${char.charCodeAt(0).toString(16).padStart(4, '0')}`,
  )
}

/** Delimiter per OpenAPI style when explode=false. */
const STYLE_DELIMITERS: Record<string, string> = {
  form: ',',
  spaceDelimited: ' ',
  pipeDelimited: '|',
}

function resolveRef(
  schema: unknown,
  definitions: Record<string, JsonSchema>,
  seen: ReadonlySet<string>,
): [unknown, ReadonlySet<string>] {
  while (isPlainObject(schema) && typeof schema.$ref === 'string') {
    const ref = schema.$ref
    if (seen.has(ref)) return [false, seen]
    seen = new Set([...seen, ref])
    // A ref that isn't in the definitions says nothing about the value.
    schema = definitions[ref.split('/').pop() as string] ?? true
  }
  return [schema, seen]
}

const COMPOSITIONS = ['allOf', 'anyOf', 'oneOf'] as const

/** Whether every `allOf` member, and some `anyOf`/`oneOf` member, passes. */
function compositionsPass(schema: JsonSchema, passes: (member: unknown) => boolean): boolean {
  return COMPOSITIONS.every((keyword) => {
    const members = schema[keyword]
    if (!Array.isArray(members) || members.length === 0) return true
    return keyword === 'allOf' ? members.every(passes) : members.some(passes)
  })
}

/** Whether a schema accepts an object value. A schema with no type does. */
function admitsObject(
  schema: unknown,
  definitions: Record<string, JsonSchema>,
  seen: ReadonlySet<string> = new Set(),
): boolean {
  const [resolved, active] = resolveRef(schema, definitions, seen)
  if (!isPlainObject(resolved)) return resolved === true
  const { type } = resolved
  if (type !== undefined && type !== 'object' && !(Array.isArray(type) && type.includes('object'))) {
    return false
  }
  return compositionsPass(resolved, (member) => admitsObject(member, definitions, active))
}

function declaredProperties(
  schema: unknown,
  definitions: Record<string, JsonSchema>,
  seen: ReadonlySet<string> = new Set(),
): Set<string> {
  const [resolved, active] = resolveRef(schema, definitions, seen)
  if (!isPlainObject(resolved)) return new Set()
  const names = new Set(Object.keys(isPlainObject(resolved.properties) ? resolved.properties : {}))
  for (const keyword of COMPOSITIONS) {
    const members = resolved[keyword]
    if (!Array.isArray(members)) continue
    for (const member of members) {
      for (const name of declaredProperties(member, definitions, active)) names.add(name)
    }
  }
  return names
}

function allowsUndeclaredProperty(
  schema: unknown,
  key: string,
  definitions: Record<string, JsonSchema>,
  seen: ReadonlySet<string> = new Set(),
): boolean {
  const [resolved, active] = resolveRef(schema, definitions, seen)
  if (!isPlainObject(resolved)) return true
  if (resolved.additionalProperties === false) {
    const patterns = isPlainObject(resolved.patternProperties) ? resolved.patternProperties : {}
    const matches = Object.keys(patterns).some((pattern) => {
      try {
        return new RegExp(pattern, 'u').test(key)
      } catch {
        return true
      }
    })
    if (!matches) return false
  }
  return compositionsPass(resolved, (member) =>
    allowsUndeclaredProperty(member, key, definitions, active),
  )
}

/** Some backends ignore case, and some read `a[b]` or `[a]` as part of `a`. */
function baseName(name: string): string {
  return (name.split(/[[\]]/).find(Boolean) ?? '').toLowerCase()
}

/**
 * Reject object keys that would set a query parameter the caller doesn't own.
 * An exploded object sends each key as a parameter of its own.
 */
function checkExplodedNames(route: HTTPRoute, param: ParameterInfo, value: object): void {
  const names = declaredProperties(param.schema, route.requestSchemas)
  const taken = new Set(
    route.parameters
      .filter((other) => other.location === 'query' && other.name !== param.name)
      .map((other) => baseName(other.name)),
  )
  for (const key of Object.keys(value)) {
    if (names.has(key)) continue
    if (!allowsUndeclaredProperty(param.schema, key, route.requestSchemas)) {
      throw new Error(`Unknown property '${key}' in query parameter '${param.name}'`)
    }
    if (taken.has(baseName(key))) {
      throw new Error(
        `Property '${key}' in query parameter '${param.name}' would set another query parameter of the request`,
      )
    }
  }
}

/**
 * The route's parameter map. Routes from the parser carry one. A route built by
 * hand may omit it, so build the map the parser would have, on a copy because
 * building it edits the body schema. An empty map on a route with no
 * parameters and no body is already complete.
 */
function parameterMapOf(route: HTTPRoute): Record<string, ParameterMapping> {
  if (Object.keys(route.parameterMap).length > 0) return route.parameterMap
  if (route.parameters.length === 0 && !route.requestBody) return {}
  const [, parameterMap] = combineSchemasAndMapParams({
    ...route,
    ...(route.requestBody ? { requestBody: structuredClone(route.requestBody) } : {}),
  })
  for (const { name, location } of route.parameters) {
    parameterMap[`${name}__${location}`] ??= { location, openapiName: name }
  }
  return parameterMap
}

interface UnflattenedArguments {
  pathParams: Record<string, unknown>
  queryParams: Record<string, unknown>
  headerParams: Record<string, unknown>
  cookieParams: Record<string, unknown>
  body: unknown
}

/** Map flat arguments back to their OpenAPI locations via the parameter map. */
function unflattenArguments(
  route: HTTPRoute,
  flatArgs: Record<string, unknown>,
  logger?: ResolvedLogger,
): UnflattenedArguments {
  const pathParams: Record<string, unknown> = {}
  const queryParams: Record<string, unknown> = {}
  const headerParams: Record<string, unknown> = {}
  const cookieParams: Record<string, unknown> = {}
  const bodyProps: Record<string, unknown> = {}

  const buckets: Record<string, Record<string, unknown>> = {
    path: pathParams,
    query: queryParams,
    header: headerParams,
    cookie: cookieParams,
    body: bodyProps,
  }

  const parameterMap = parameterMapOf(route)
  const schemas = new Map(route.parameters.map((p) => [`${p.location}:${p.name}`, p.schema]))
  for (const [argName, value] of Object.entries(flatArgs)) {
    if (value === undefined) continue // optional parameter omitted

    if (!Object.hasOwn(parameterMap, argName)) {
      warn(`Argument '${argName}' not found in parameter map for ${route.operationId ?? route.path}`, logger)
      continue
    }
    const mapping = parameterMap[argName]
    if (value === null && !mapping.sendsNull) continue
    if (
      mapping.location !== 'body' &&
      isPlainObject(value) &&
      !admitsObject(schemas.get(`${mapping.location}:${mapping.openapiName}`) ?? {}, route.requestSchemas)
    ) {
      throw new Error(
        `Argument '${argName}' is an object, but ${mapping.location} parameter '${mapping.openapiName}' does not accept one`,
      )
    }
    buckets[mapping.location][mapping.openapiName] = value
  }

  // Body construction: an object-typed OR object-like (has at least one
  // property, e.g. allOf-merged) body schema keeps the property map; a
  // genuine non-object schema with exactly one property sends the value
  // directly.
  let body: unknown
  if (Object.keys(bodyProps).length > 0) {
    const contentSchema = route.requestBody?.contentSchema
    if (contentSchema && Object.keys(contentSchema).length > 0) {
      const contentType = Object.keys(contentSchema)[0]
      const bodySchema = contentSchema[contentType]

      if (
        isPlainObject(bodySchema) &&
        (bodySchema.type === 'object' || truthy(bodySchema.properties))
      ) {
        body = bodyProps
      } else if (Object.keys(bodyProps).length === 1) {
        body = Object.values(bodyProps)[0]
      } else {
        body = bodyProps
      }
    } else {
      body = bodyProps
    }
  }

  return { pathParams, queryParams, headerParams, cookieParams, body }
}

/**
 * Serialize query values per their OpenAPI style/explode settings. Exploded
 * arrays stay arrays (the key repeats in the query string); explode=false
 * joins with the style's delimiter; exploded objects fan out into separate
 * keys (bare property names for form style, `key[prop]` for deepObject).
 */
function serializeQueryParams(
  route: HTTPRoute,
  queryParams: Record<string, unknown>,
): Record<string, unknown> {
  if (Object.keys(queryParams).length === 0) return queryParams

  const paramLookup = new Map<string, ParameterInfo>(
    route.parameters.filter((p) => p.location === 'query').map((p) => [p.name, p]),
  )

  const serialized: Record<string, unknown> = {}
  const assign = (name: string, value: unknown) => {
    if (Object.hasOwn(serialized, name)) {
      throw new Error(`Query parameter '${name}' is set by more than one argument`)
    }
    serialized[name] = value
  }
  for (const [key, value] of Object.entries(queryParams)) {
    const paramInfo = paramLookup.get(key)
    if (paramInfo !== undefined) {
      if (isJsonMediaType(paramInfo.contentType)) {
        assign(key, JSON.stringify(value))
        continue
      }
      const style = paramInfo.style ?? 'form'
      // OpenAPI defaults explode to true for the form style only; space- and
      // pipe-delimited arrays default to false, joining with their delimiter
      // instead of repeating the key (Python parity).
      const explode =
        paramInfo.explode ??
        !(
          Array.isArray(value) &&
          (style === 'spaceDelimited' || style === 'pipeDelimited')
        )
      if (isPlainObject(value)) {
        if (Object.keys(value).length === 0) continue
        if (explode) {
          if (style !== 'deepObject') checkExplodedNames(route, paramInfo, value)
          for (const [propKey, propValue] of Object.entries(value)) {
            const propertyName =
              style === 'deepObject'
                ? `${key}[${queryScalarToStr(propKey)}]`
                : queryScalarToStr(propKey)
            assign(propertyName, queryScalarToStr(propValue))
          }
        } else {
          const delimiter = STYLE_DELIMITERS[style] ?? ','
          // form,explode=false on objects: key,value pairs (R,100,G,200).
          const parts: string[] = []
          for (const [propKey, propValue] of Object.entries(value)) {
            parts.push(queryScalarToStr(propKey), queryScalarToStr(propValue))
          }
          assign(key, parts.join(delimiter))
        }
        continue
      }
      if (!explode && Array.isArray(value)) {
        if (value.length === 0) continue
        const delimiter = STYLE_DELIMITERS[style] ?? ','
        assign(key, value.map(queryScalarToStr).join(delimiter))
        continue
      }
    }
    assign(key, value)
  }
  return serialized
}

/**
 * Percent-encode everything outside RFC 6265 cookie-octets, and `%` itself, so
 * a value stays one cookie.
 */
function encodeCookie(value: string): string {
  return value.replace(/[^!#$&'()*+\-./0-9:<=>?@A-Z[\]^_`a-z{|}~]/gu, encodeURIComponent)
}

function cookieValue(value: unknown): string {
  const items = isPlainObject(value) ? Object.entries(value).flat() : Array.isArray(value) ? value : [value]
  return items.map((item) => encodeCookie(queryScalarToStr(item))).join(',')
}

const MAX_PATH_DECODINGS = 32

/**
 * Reject a path value that could move the request to another route. `new URL()`
 * resolves `%2E%2E` as a dot segment, and servers often decode the path before
 * they route it, so every encoding layer is checked.
 */
function checkPathValue(name: string, value: string, allowSlashes: boolean): void {
  let decoded = value
  for (let layer = 0; layer < MAX_PATH_DECODINGS; layer++) {
    const segments = decoded.split(/[\\/]/)
    if (segments.some((segment) => segment === '.' || segment === '..')) {
      throw new Error(`Path parameter '${name}' cannot contain dot segments`)
    }
    if (!allowSlashes && segments.length > 1) {
      throw new Error(
        `Path parameter '${name}' cannot contain slashes. If the API needs them, set allowPathSlashes: true`,
      )
    }
    const expanded = decoded.replace(/%([0-7][0-9a-f])/gi, (_, hex: string) =>
      String.fromCharCode(parseInt(hex, 16)),
    )
    if (expanded === decoded) return
    decoded = expanded
  }
  throw new Error(`Path parameter '${name}' has too many encoding layers`)
}

/**
 * Percent-encode a path parameter value. Everything outside [A-Za-z0-9_~-]
 * is encoded (Python `quote(safe="")` parity), `.` included.
 */
function quotePathValue(value: string): string {
  return encodeURIComponent(value)
    .replace(/[!'()*]/g, (c) => `%${c.charCodeAt(0).toString(16).toUpperCase()}`)
    .replace(/\./g, '%2E')
}

const PATH_TEMPLATE_PARAM = /\{([^{}]+)\}/g

function pathTemplateNames(pathTemplate: string): string[] {
  return [...new Set(Array.from(pathTemplate.matchAll(PATH_TEMPLATE_PARAM), (match) => match[1]))]
}

/**
 * Name the arguments for declared path parameters that have no value.
 *
 * A path parameter is satisfied when any argument mapped to it is present and
 * not null; `buildRequest` drops null path values, so null counts as missing.
 * Only parameters that appear in the path template and that the caller can
 * supply through the parameter map are checked. A template placeholder with no
 * declared parameter is a spec fault, which `buildRequest` still reports.
 */
export function missingPathArguments(route: HTTPRoute, args: Record<string, unknown>): string[] {
  const templateNames = new Set(pathTemplateNames(route.path))
  const aliases = new Map<string, string[]>()
  for (const [argName, mapping] of Object.entries(route.parameterMap)) {
    if (mapping.location === 'path') {
      aliases.set(mapping.openapiName, [...(aliases.get(mapping.openapiName) ?? []), argName])
    }
  }
  return route.parameters.flatMap((param) => {
    if (param.location !== 'path' || !templateNames.has(param.name)) return []
    const names = aliases.get(param.name)
    if (!names) return []
    return names.every((name) => args[name] === undefined || args[name] === null) ? [names[0]] : []
  })
}

/** Substitute path parameters into the template and join with the base URL. */
function buildUrl(
  pathTemplate: string,
  pathParams: Record<string, unknown>,
  baseUrl: string,
  allowPathSlashes: boolean,
): string {
  const missing = pathTemplateNames(pathTemplate).filter((name) => !(name in pathParams))
  if (missing.length > 0) {
    const names = missing.map((name) => `'${name}'`).join(', ')
    throw new Error(`Missing required path parameters: {${names}}`)
  }

  let urlPath = pathTemplate
  for (const [paramName, paramValue] of Object.entries(pathParams)) {
    const placeholder = `{${paramName}}`
    if (urlPath.includes(placeholder)) {
      const value = String(paramValue)
      checkPathValue(paramName, value, allowPathSlashes)
      urlPath = urlPath.split(placeholder).join(quotePathValue(value))
    }
  }
  const base = `${baseUrl.replace(/\/+$/, '')}/`
  // The `./` keeps a leading "name:" segment (e.g. "/job-1:cancel") from
  // being read as a URL scheme.
  return new URL(`./${urlPath.replace(/^\/+/, '')}`, base).toString()
}

/**
 * Serialize a header parameter value per OpenAPI `simple` style (default
 * `explode = false`), or as ASCII-safe JSON when declared with a JSON media type.
 */
function serializeHeaderValue(param: ParameterInfo | undefined, value: unknown): string {
  if (param !== undefined && isJsonMediaType(param.contentType)) {
    return jsonHeaderValue(value)
  }
  if (isPlainObject(value)) {
    const entries = Object.entries(value)
    if (param?.explode) {
      return entries.map(([k, v]) => `${queryScalarToStr(k)}=${queryScalarToStr(v)}`).join(',')
    }
    return entries.flatMap(([k, v]) => [queryScalarToStr(k), queryScalarToStr(v)]).join(',')
  }
  if (Array.isArray(value)) {
    return value.map(queryScalarToStr).join(',')
  }
  return queryScalarToStr(value)
}

/**
 * Build the complete HTTP request for a route from flat tool arguments,
 * handling all OpenAPI serialization rules.
 */
export function buildRequest(
  route: HTTPRoute,
  flatArgs: Record<string, unknown>,
  baseUrl: string,
  logger?: ResolvedLogger,
  allowPathSlashes = false,
): DirectedRequest {
  const { pathParams, queryParams, headerParams, cookieParams, body } = unflattenArguments(
    route,
    flatArgs,
    logger,
  )

  const serializedQuery = serializeQueryParams(route, queryParams)

  const url = new URL(buildUrl(route.path, pathParams, baseUrl, allowPathSlashes))
  for (const [key, value] of Object.entries(serializedQuery)) {
    if (Array.isArray(value)) {
      for (const item of value) url.searchParams.append(key, queryScalarToStr(item))
    } else {
      url.searchParams.append(key, queryScalarToStr(value))
    }
  }

  const headers: Record<string, string> = {}
  const headerParamLookup = new Map<string, ParameterInfo>(
    route.parameters.filter((p) => p.location === 'header').map((p) => [p.name, p]),
  )
  for (const [key, value] of Object.entries(headerParams)) {
    headers[key] = serializeHeaderValue(headerParamLookup.get(key), value)
  }
  const cookiePairs = Object.entries(cookieParams).map(
    ([key, value]) => `${key}=${cookieValue(value)}`,
  )
  if (cookiePairs.length > 0) {
    headers.cookie = cookiePairs.join('; ')
  }

  // Declared content type from the spec: raw value for the outgoing header
  // (preserves parameters like charset), normalized for dispatch matching.
  let rawContentType: string | undefined
  let declaredContentType: string | undefined
  const contentSchema = route.requestBody?.contentSchema
  if (contentSchema && Object.keys(contentSchema).length > 0) {
    rawContentType = Object.keys(contentSchema)[0]
    declaredContentType = rawContentType.split(';')[0].trim().toLowerCase()
  }

  let requestBody: DirectedRequest['body']
  if (body !== null && body !== undefined) {
    if (declaredContentType === 'multipart/form-data' && isPlainObject(body)) {
      const form = new FormData()
      for (const [key, value] of Object.entries(body)) {
        if (value instanceof Uint8Array) {
          form.append(key, new Blob([value as BlobPart]))
        } else {
          form.append(key, queryScalarToStr(value))
        }
      }
      requestBody = form
      // fetch sets the multipart boundary header itself.
    } else if (declaredContentType === 'application/x-www-form-urlencoded' && isPlainObject(body)) {
      const params = new URLSearchParams()
      for (const [key, value] of Object.entries(body)) {
        params.append(key, queryScalarToStr(value))
      }
      requestBody = params
    } else if (isPlainObject(body) || Array.isArray(body)) {
      requestBody = JSON.stringify(body)
      // JSON-compatible types like application/json-patch+json keep their
      // declared content type; everything else is plain application/json.
      headers['content-type'] =
        declaredContentType !== undefined &&
        declaredContentType !== 'application/json' &&
        declaredContentType.includes('json')
          ? (rawContentType as string)
          : 'application/json'
    } else {
      const jsonStringBody =
        typeof body === 'string' &&
        declaredContentType !== undefined &&
        (declaredContentType === 'application/json' ||
          (declaredContentType.startsWith('application/') && declaredContentType.endsWith('+json')))
      // A JSON string primitive needs its quotes to parse; non-JSON scalars
      // such as text/plain stay raw.
      requestBody = jsonStringBody ? JSON.stringify(body) : String(body)
      if (rawContentType !== undefined) {
        headers['content-type'] = rawContentType
      }
    }
  }

  return {
    method: route.method.toUpperCase(),
    url: url.toString(),
    headers,
    ...(requestBody !== undefined ? { body: requestBody } : {}),
  }
}

/** @internal Exported for the resource template path-argument reverse lookup. */
export function pathArgumentName(route: HTTPRoute, parameterName: string): string {
  for (const [argumentName, mapping] of Object.entries(route.parameterMap)) {
    if (mapping.location === 'path' && mapping.openapiName === parameterName) {
      return argumentName
    }
  }
  return parameterName
}
