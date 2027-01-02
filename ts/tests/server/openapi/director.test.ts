import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { buildRequest } from '../../../src/server/openapi/director'
import { parseOpenAPIToHttpRoutes } from '../../../src/server/openapi/parser'
import type { HTTPRoute, ParameterInfo } from '../../../src/server/openapi/types'

const petstore = JSON.parse(
  readFileSync(
    fileURLToPath(new URL('../../fixtures/openapi/petstore-3.1.json', import.meta.url)),
    'utf8',
  ),
)
const routes = parseOpenAPIToHttpRoutes(petstore)

function fixtureRoute(method: string, path: string): HTTPRoute {
  const route = routes.find((r) => r.method === method && r.path === path)
  if (!route) throw new Error(`route ${method} ${path} not found`)
  return route
}

function makeRoute(partial: Partial<HTTPRoute>): HTTPRoute {
  return {
    path: '/x',
    method: 'GET',
    tags: [],
    parameters: [],
    responses: {},
    requestSchemas: {},
    responseSchemas: {},
    extensions: {},
    openapiVersion: '3.1.0',
    flatParamSchema: {},
    parameterMap: {},
    ...partial,
  }
}

function queryParam(
  overrides: Partial<ParameterInfo> & Pick<ParameterInfo, 'name'>,
): ParameterInfo {
  return { location: 'query', required: false, schema: {}, ...overrides }
}

const BASE = 'https://api.example.com/v1'

describe('buildRequest', () => {
  it('substitutes and strictly encodes path parameters', () => {
    const request = buildRequest(fixtureRoute('GET', '/pets/{petId}'), { petId: 42 }, BASE)
    expect(request).toEqual({
      method: 'GET',
      url: 'https://api.example.com/v1/pets/42',
      headers: {},
    })

    const encoded = buildRequest(
      fixtureRoute('GET', '/pets/{petId}'),
      { petId: 'a.b c?d#e' },
      BASE,
    )
    expect(encoded.url).toBe('https://api.example.com/v1/pets/a%2Eb%20c%3Fd%23e')
  })

  describe('path values that could reach another route', () => {
    const route = makeRoute({
      path: '/pets/{id}/info',
      parameters: [{ name: 'id', location: 'path', required: true, schema: {} }],
      parameterMap: { id: { location: 'path', openapiName: 'id' } },
    })

    it.each(['.', '..', '../x', 'x/..', 'x\\..\\y', '%2e%2e', '%252E%252e', '..%2Fx', 'x%5c..'])(
      'rejects the dot segment in %s, even with slashes allowed',
      (id) => {
        expect(() => buildRequest(route, { id }, BASE)).toThrow(/cannot contain/)
        expect(() => buildRequest(route, { id }, BASE, undefined, true)).toThrow(
          "Path parameter 'id' cannot contain dot segments",
        )
      },
    )

    it.each(['a/b', '/a', 'a/', 'a\\b', 'a%2Fb', 'a%252fb', 'a%5Cb'])(
      'rejects the slash in %s unless allowPathSlashes is set',
      (id) => {
        expect(() => buildRequest(route, { id }, BASE)).toThrow('allowPathSlashes: true')
        expect(buildRequest(route, { id }, BASE, undefined, true).url).toBe(
          `${BASE}/pets/${encodeURIComponent(id)}/info`,
        )
      },
    )

    it('rejects a value with too many encoding layers', () => {
      expect(() => buildRequest(route, { id: `%${'25'.repeat(40)}2f` }, BASE)).toThrow(
        'too many encoding layers',
      )
    })

    it.each(['..name', '.hidden', 'v1.2.3', '100%', '%zz', 'caf\u00e9', '%ff'])('accepts %s', (id) => {
      const { url } = buildRequest(route, { id }, BASE)
      const segment = new URL(url).pathname.split('/')[3]
      expect(decodeURIComponent(segment)).toBe(id)
      expect(new URL(url).pathname).toBe(`/v1/pets/${segment}/info`)
    })
  })

  it('requires a value for every path template parameter', () => {
    const route = makeRoute({
      path: '/orgs/{org}/repos/{repo}/{org}',
      parameters: [
        { name: 'org', location: 'path', required: true, schema: {} },
        { name: 'repo', location: 'path', required: true, schema: {} },
      ],
    })
    expect(() => buildRequest(route, {}, BASE)).toThrow(
      "Missing required path parameters: {'org', 'repo'}",
    )
    expect(() => buildRequest(route, { org: 'acme' }, BASE)).toThrow(
      "Missing required path parameters: {'repo'}",
    )
  })

  it.each([
    ['', 'https://api.example.com/v1/pets/'],
    [0, 'https://api.example.com/v1/pets/0'],
  ])('accepts the falsy path value %j', (petId, url) => {
    expect(buildRequest(fixtureRoute('GET', '/pets/{petId}'), { petId }, BASE).url).toBe(url)
  })

  it('routes suffixed arguments back to their locations', () => {
    const request = buildRequest(
      fixtureRoute('PUT', '/pets/{petId}'),
      { petId__path: 7, petId: 9, name: 'Rex' },
      BASE,
    )
    expect(request.method).toBe('PUT')
    expect(request.url).toBe('https://api.example.com/v1/pets/7')
    expect(request.headers['content-type']).toBe('application/json')
    expect(JSON.parse(request.body as string)).toEqual({ petId: 9, name: 'Rex' })
  })

  it('drops null and undefined query arguments', () => {
    const request = buildRequest(
      fixtureRoute('GET', '/pets'),
      { limit: null, status: undefined, tags: ['a'] },
      BASE,
    )
    expect(request.url).toBe('https://api.example.com/v1/pets?tags=a')
  })

  it('skips arguments that are not in the parameter map', () => {
    const request = buildRequest(fixtureRoute('GET', '/pets'), { unknown: 'x' }, BASE)
    expect(request.url).toBe('https://api.example.com/v1/pets')
  })

  it('serializes query styles: repeat, comma, space, pipe, deepObject', () => {
    const repeat = buildRequest(
      makeRoute({
        parameters: [queryParam({ name: 'ids' })],
        parameterMap: { ids: { location: 'query', openapiName: 'ids' } },
      }),
      { ids: [1, 2] },
      BASE,
    )
    expect(repeat.url).toBe('https://api.example.com/v1/x?ids=1&ids=2')

    const form = buildRequest(fixtureRoute('GET', '/pets'), { tags: ['a', 'b'] }, BASE)
    expect(form.url).toBe('https://api.example.com/v1/pets?tags=a%2Cb')

    const filter = buildRequest(
      fixtureRoute('GET', '/filter'),
      {
        ids: [1, 2],
        codes: ['x', 'y'],
        filter: { color: 'red', size: 5 },
      },
      BASE,
    )
    const url = new URL(filter.url)
    expect(url.searchParams.get('ids')).toBe('1 2')
    expect(url.searchParams.get('codes')).toBe('x|y')
    expect(url.searchParams.get('filter[color]')).toBe('red')
    expect(url.searchParams.get('filter[size]')).toBe('5')
  })

  it('defaults explode to false for space- and pipe-delimited arrays when omitted', () => {
    const route = makeRoute({
      parameters: [
        queryParam({ name: 'ids', style: 'spaceDelimited' }),
        queryParam({ name: 'codes', style: 'pipeDelimited' }),
      ],
      parameterMap: {
        ids: { location: 'query', openapiName: 'ids' },
        codes: { location: 'query', openapiName: 'codes' },
      },
    })
    const url = new URL(buildRequest(route, { ids: [1, 2], codes: ['x', 'y'] }, BASE).url)
    expect(url.searchParams.get('ids')).toBe('1 2')
    expect(url.searchParams.get('codes')).toBe('x|y')
  })

  it('fans exploded form-style objects out into bare property keys', () => {
    const request = buildRequest(
      makeRoute({
        parameters: [queryParam({ name: 'coords', explode: true })],
        parameterMap: { coords: { location: 'query', openapiName: 'coords' } },
      }),
      { coords: { lat: 1, lon: 2 } },
      BASE,
    )
    expect(request.url).toBe('https://api.example.com/v1/x?lat=1&lon=2')
  })

  it('joins non-exploded objects as key,value pairs', () => {
    const request = buildRequest(
      makeRoute({
        parameters: [queryParam({ name: 'color', explode: false })],
        parameterMap: { color: { location: 'query', openapiName: 'color' } },
      }),
      { color: { R: 100, G: 200 } },
      BASE,
    )
    expect(new URL(request.url).searchParams.get('color')).toBe('R,100,G,200')
  })

  it('lowercases booleans in query, header, and cookie values', () => {
    const request = buildRequest(
      makeRoute({
        parameters: [
          queryParam({ name: 'active' }),
          queryParam({ name: 'X-Flag', location: 'header' }),
          queryParam({ name: 'session', location: 'cookie' }),
        ],
        parameterMap: {
          active: { location: 'query', openapiName: 'active' },
          'X-Flag': { location: 'header', openapiName: 'X-Flag' },
          session: { location: 'cookie', openapiName: 'session' },
        },
      }),
      { active: true, 'X-Flag': false, session: true },
      BASE,
    )
    expect(request.url).toBe('https://api.example.com/v1/x?active=true')
    expect(request.headers['X-Flag']).toBe('false')
    expect(request.headers.cookie).toBe('session=true')
  })

  it('serializes object header parameters using OpenAPI simple style (issue #8173)', () => {
    const spec = {
      openapi: '3.1.0',
      info: { title: 'Demo', version: '1.0.0' },
      paths: {
        '/items': {
          get: {
            operationId: 'listItems',
            parameters: [
              {
                name: 'X-Filter',
                in: 'header',
                schema: {
                  type: 'object',
                  properties: { role: { type: 'string' }, region: { type: 'string' } },
                },
              },
              {
                name: 'X-Filter-Explode',
                in: 'header',
                explode: true,
                schema: {
                  type: 'object',
                  properties: { role: { type: 'string' }, region: { type: 'string' } },
                },
              },
              {
                name: 'X-Tags',
                in: 'header',
                schema: { type: 'array', items: { type: 'string' } },
              },
              {
                name: 'X-Meta',
                in: 'header',
                content: {
                  'application/json': {
                    schema: { type: 'object', properties: { role: { type: 'string' } } },
                  },
                },
              },
            ],
            responses: { '200': { description: 'OK' } },
          },
        },
      },
    }
    const [route] = parseOpenAPIToHttpRoutes(spec)
    const request = buildRequest(
      route,
      {
        'X-Filter': { role: 'admin', region: 'us' },
        'X-Filter-Explode': { role: 'admin', region: 'us' },
        'X-Tags': ['alpha', 'beta'],
        'X-Meta': { role: 'admin' },
      },
      BASE,
    )
    expect(request.headers['X-Filter']).toBe('role,admin,region,us')
    expect(request.headers['X-Filter-Explode']).toBe('role=admin,region=us')
    expect(request.headers['X-Tags']).toBe('alpha,beta')
    expect(request.headers['X-Meta']).toBe('{"role":"admin"}')
  })

  it('sends object bodies as JSON with the declared content type', () => {
    const request = buildRequest(
      fixtureRoute('POST', '/pets'),
      { id: 1, name: 'Rex', category: { id: 2, name: 'dogs' } },
      BASE,
    )
    expect(request.headers['content-type']).toBe('application/json')
    expect(JSON.parse(request.body as string)).toEqual({
      id: 1,
      name: 'Rex',
      category: { id: 2, name: 'dogs' },
    })
  })

  it('sends a dictionary as the entire JSON body alongside a path parameter', () => {
    const route = makeRoute({
      method: 'POST',
      path: '/products/{id}',
      parameters: [{ name: 'id', location: 'path', required: true, schema: { type: 'string' } }],
      requestBody: {
        required: true,
        contentSchema: {
          'application/json': {
            type: 'object',
            title: 'Labels',
            additionalProperties: { type: 'string' },
          },
        },
      },
    })
    const request = buildRequest(route, { id: '42', labels: { color: 'red' } }, BASE)
    expect(request.url).toBe(BASE + '/products/42')
    expect(request.body).toBe(JSON.stringify({ color: 'red' }))
  })

  it('sends a single non-object JSON body property as an encoded JSON string', () => {
    const request = buildRequest(fixtureRoute('POST', '/notes'), { note_text: 'hello' }, BASE)
    // The schema is a string primitive under application/json, so the value
    // must keep its JSON quotes to parse.
    expect(request.body).toBe('"hello"')
    expect(request.headers['content-type']).toBe('application/json')
  })

  it('keeps JSON-compatible non-json content types on the header', () => {
    const route = makeRoute({
      method: 'PATCH',
      requestBody: {
        required: true,
        contentSchema: {
          'application/json-patch+json': { type: 'array', items: { type: 'object' } },
        },
      },
      parameterMap: { ops: { location: 'body', openapiName: 'ops', wholeBody: true, sendsNull: false } },
    })
    const request = buildRequest(route, { ops: [{ op: 'add' }] }, BASE)
    expect(request.headers['content-type']).toBe('application/json-patch+json')
    expect(JSON.parse(request.body as string)).toEqual([{ op: 'add' }])
  })

  it('builds multipart form data', () => {
    const request = buildRequest(
      fixtureRoute('POST', '/upload'),
      { file: new Uint8Array([1, 2, 3]), description: 'binary', flag: true },
      BASE,
    )
    expect(request.body).toBeInstanceOf(FormData)
    const form = request.body as FormData
    expect(form.get('description')).toBe('binary')
    expect(form.get('file')).toBeInstanceOf(Blob)
  })

  it('sends multipart array values as repeated parts without joining commas', () => {
    const route = makeRoute({
      method: 'POST',
      requestBody: {
        required: true,
        contentSchema: {
          'multipart/form-data': {
            type: 'object',
            properties: { tags: { type: 'array', items: { type: 'string' } } },
          },
        },
      },
      parameterMap: { tags: { location: 'body', openapiName: 'tags', sendsNull: false } },
    })

    const single = buildRequest(route, { tags: ['red,blue'] }, BASE).body as FormData
    const multiple = buildRequest(route, { tags: ['red', 'blue'] }, BASE).body as FormData

    expect(single.getAll('tags')).toEqual(['red,blue'])
    expect(multiple.getAll('tags')).toEqual(['red', 'blue'])
  })

  it('builds urlencoded bodies', () => {
    const route = makeRoute({
      method: 'POST',
      requestBody: {
        required: true,
        contentSchema: {
          'application/x-www-form-urlencoded': {
            type: 'object',
            properties: { a: { type: 'string' }, b: { type: 'boolean' } },
          },
        },
      },
      parameterMap: {
        a: { location: 'body', openapiName: 'a', sendsNull: false },
        b: { location: 'body', openapiName: 'b', sendsNull: false },
      },
    })
    const request = buildRequest(route, { a: 'x', b: true }, BASE)
    expect(request.body).toBeInstanceOf(URLSearchParams)
    expect((request.body as URLSearchParams).toString()).toBe('a=x&b=true')
  })

  it('sends raw scalar bodies with the declared content type', () => {
    const route = makeRoute({
      method: 'POST',
      requestBody: {
        required: true,
        contentSchema: { 'text/plain': { type: 'string' } },
      },
      parameterMap: { text: { location: 'body', openapiName: 'text', wholeBody: true, sendsNull: false } },
    })
    const request = buildRequest(route, { text: 'raw body' }, BASE)
    expect(request.body).toBe('raw body')
    expect(request.headers['content-type']).toBe('text/plain')
  })

  it.each(['application/json', 'application/vnd.api+json; charset=utf-8'])(
    'JSON-encodes a string body declared as %s',
    (contentType) => {
      const route = makeRoute({
        method: 'POST',
        requestBody: {
          required: true,
          contentSchema: { [contentType]: { type: 'string' } },
        },
        parameterMap: { text: { location: 'body', openapiName: 'text', wholeBody: true, sendsNull: false } },
      })
      const request = buildRequest(route, { text: 'say "hi"\nbye' }, BASE)
      expect(request.body).toBe('"say \\"hi\\"\\nbye"')
      expect(request.headers['content-type']).toBe(contentType)
    },
  )

  it('builds the parameter map of a route that declares parameters without one', () => {
    const route = makeRoute({
      path: '/things/{id}',
      parameters: [
        { name: 'id', location: 'path', required: true, schema: {} },
        queryParam({ name: 'q' }),
      ],
      parameterMap: {},
    })
    const request = buildRequest(route, { id__path: 5, q: 'find', extra: 'body' }, BASE)
    expect(request.url).toBe('https://api.example.com/v1/things/5?q=find')
    expect(request.body).toBeUndefined()
  })

  it('joins base URLs without duplicate slashes', () => {
    const route = fixtureRoute('GET', '/pets')
    expect(buildRequest(route, {}, 'https://api.example.com/v1/').url).toBe(
      'https://api.example.com/v1/pets',
    )
    expect(buildRequest(route, {}, 'https://api.example.com').url).toBe(
      'https://api.example.com/pets',
    )
  })

  it('keeps a first path segment that contains a colon', () => {
    const literal = makeRoute({ path: '/things:batchGet' })
    expect(buildRequest(literal, {}, BASE).url).toBe('https://api.example.com/v1/things:batchGet')

    const templated = makeRoute({
      path: '/{job}:cancel',
      method: 'POST',
      parameters: [{ name: 'job', location: 'path', required: true, schema: {} }],
      parameterMap: { job: { location: 'path', openapiName: 'job' } },
    })
    expect(buildRequest(templated, { job: 'abc123' }, BASE).url).toBe(
      'https://api.example.com/v1/abc123:cancel',
    )
    expect(buildRequest(templated, { job: 'abc123' }, 'https://api.example.com').url).toBe(
      'https://api.example.com/abc123:cancel',
    )
  })

  it('still routes an argument for a filtered readOnly property into the body', () => {
    const spec = {
      openapi: '3.0.3',
      info: { title: 't', version: '1' },
      paths: {
        '/widgets/{wid}': {
          put: {
            operationId: 'updateWidget',
            parameters: [
              { name: 'wid', in: 'path', required: true, schema: { type: 'string' } },
            ],
            requestBody: {
              required: true,
              content: {
                'application/json': {
                  schema: {
                    type: 'object',
                    properties: {
                      id: { type: 'integer', readOnly: true },
                      name: { type: 'string' },
                    },
                    required: ['name'],
                  },
                },
              },
            },
            responses: { '200': { description: 'ok' } },
          },
        },
      },
    }
    const [route] = parseOpenAPIToHttpRoutes(spec)
    // The advertised schema hides the readOnly field...
    expect(
      (route.flatParamSchema.properties as Record<string, unknown>).id,
    ).toBeUndefined()
    // ...but the parameter map still routes it if a caller sends it anyway.
    const request = buildRequest(route, { wid: 'w1', name: 'n', id: 7 }, BASE)
    expect(JSON.parse(request.body as string)).toEqual({ name: 'n', id: 7 })
  })

  it('JSON-wraps a single body field when the body schema is an allOf-merged object (issue #83)', () => {
    const spec = {
      openapi: '3.1.0',
      info: { title: 't', version: '1' },
      paths: {
        '/notifications': {
          post: {
            operationId: 'notifications_create',
            requestBody: {
              content: {
                'application/json': {
                  schema: {
                    allOf: [{ $ref: '#/components/schemas/notification' }],
                    required: ['body'],
                  },
                },
              },
            },
            responses: { '201': { description: 'created' } },
          },
        },
      },
      components: {
        schemas: {
          notification: {
            type: 'object',
            properties: { title: { type: 'string' }, body: { type: 'string' } },
          },
        },
      },
    }
    const [route] = parseOpenAPIToHttpRoutes(spec)
    const request = buildRequest(route, { body: 'Test' }, BASE)
    expect(request.headers['content-type']).toBe('application/json')
    expect(request.body).toBe(JSON.stringify({ body: 'Test' }))
  })

  it('still sends an allOf-wrapped primitive body as the raw value', () => {
    const spec = {
      openapi: '3.1.0',
      info: { title: 't', version: '1' },
      paths: {
        '/notes': {
          post: {
            operationId: 'notes_create',
            requestBody: {
              required: true,
              content: {
                'text/plain': {
                  schema: {
                    allOf: [{ $ref: '#/components/schemas/note_text' }],
                    description: 'The note text.',
                  },
                },
              },
            },
            responses: { '201': { description: 'created' } },
          },
        },
      },
      components: {
        schemas: { note_text: { type: 'string', title: 'Note Text' } },
      },
    }
    const [route] = parseOpenAPIToHttpRoutes(spec)
    // The merge finds no properties, so the flattener names the single body
    // argument 'body' (schema has no title at the top level) and the director
    // must keep sending the raw value with the declared content type.
    const request = buildRequest(route, { body: 'hello' }, BASE)
    expect(request.body).toBe('hello')
    expect(request.headers['content-type']).toBe('text/plain')
  })

  it('treats a body schema with properties but no explicit type as an object body', () => {
    const route = makeRoute({
      method: 'POST',
      requestBody: {
        required: true,
        contentSchema: {
          'application/json': {
            properties: { title: { type: 'string' }, body: { type: 'string' } },
          },
        },
      },
      parameterMap: {
        title: { location: 'body', openapiName: 'title', sendsNull: false },
        body: { location: 'body', openapiName: 'body', sendsNull: false },
      },
    })
    const request = buildRequest(route, { title: 'Example' }, BASE)
    expect(request.body).toBe(JSON.stringify({ title: 'Example' }))
  })
})

// Port of Python FastMCP's tests/utilities/openapi/test_null_body.py.
describe('buildRequest explicit null body properties', () => {
  function nullBodySpec(
    version: string,
    propertySchema: unknown,
    mediaType: string,
    extraContent: Record<string, unknown> = {},
  ) {
    return {
      openapi: version,
      info: { title: 'Files', version: '1.0' },
      components: {
        schemas: {
          NullableString: version.startsWith('3.0')
            ? { type: 'string', nullable: true }
            : { type: ['string', 'null'] },
        },
      },
      paths: {
        '/files': {
          patch: {
            operationId: 'update_file',
            parameters: [{ name: 'filter', in: 'query', schema: { type: 'string' } }],
            requestBody: {
              content: {
                [mediaType]: {
                  schema: {
                    type: 'object',
                    properties: { name: { type: 'string' }, folder_id: propertySchema },
                  },
                },
                ...extraContent,
              },
            },
            responses: { '200': { description: 'OK' } },
          },
        },
      },
    }
  }

  function updateFileRoute(spec: ReturnType<typeof nullBodySpec>): HTTPRoute {
    return parseOpenAPIToHttpRoutes(spec)[0]
  }

  const nullableSchemas: [string, unknown][] = [
    ['3.0.3', { type: 'string', nullable: true }],
    ['3.1.0', { type: ['string', 'null'] }],
    ['3.1.0', { anyOf: [{ type: 'string' }, { type: 'null' }] }],
    ['3.1.0', { oneOf: [{ type: 'string' }, { type: 'null' }] }],
    ['3.1.0', { $ref: '#/components/schemas/NullableString' }],
  ]
  const cases = nullableSchemas.flatMap(([version, propertySchema]) =>
    ['application/json', 'application/merge-patch+json'].flatMap((mediaType) =>
      [false, true].map((withName) => ({ version, propertySchema, mediaType, withName })),
    ),
  )

  it.each(cases)(
    'sends null for a nullable property ($version $propertySchema, $mediaType, withName=$withName)',
    ({ version, propertySchema, mediaType, withName }) => {
      const route = updateFileRoute(nullBodySpec(version, propertySchema, mediaType))
      const args: Record<string, unknown> = { folder_id: null, filter: null }
      const expected: Record<string, unknown> = { folder_id: null }
      if (withName) {
        args.name = 'report.pdf'
        expected.name = 'report.pdf'
      }

      const request = buildRequest(route, args, BASE)
      expect(JSON.parse(request.body as string)).toEqual(expected)
      expect(request.headers['content-type']).toBe(mediaType)
      expect(request.url).toBe('https://api.example.com/v1/files')

      const omitted = buildRequest(route, { name: 'report.pdf' }, BASE)
      expect(JSON.parse(omitted.body as string)).toEqual({ name: 'report.pdf' })
    },
  )

  it.each(['multipart/form-data', 'application/x-www-form-urlencoded', 'application/json'])(
    'drops null when the encoding or schema does not allow it (%s)',
    (mediaType) => {
      const propertySchema =
        mediaType === 'application/json' ? { type: 'string' } : { type: ['string', 'null'] }
      const route = updateFileRoute(nullBodySpec('3.1.0', propertySchema, mediaType))
      expect(buildRequest(route, { folder_id: null }, BASE).body).toBeUndefined()
    },
  )

  it('decides on the first declared media type', () => {
    const spec = nullBodySpec('3.1.0', { type: 'string' }, 'application/json', {
      'application/merge-patch+json': {
        schema: { type: 'object', properties: { folder_id: { type: ['string', 'null'] } } },
      },
    })
    expect(buildRequest(updateFileRoute(spec), { folder_id: null }, BASE).body).toBeUndefined()
  })
})
