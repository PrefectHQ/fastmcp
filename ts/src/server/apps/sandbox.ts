import { runInNewContext } from 'node:vm'
import type { QuickJSWASMModule, Scope } from 'quickjs-emscripten-core'
import * as Components from './components'

const TIMEOUT_MS = 2000
const MEMORY_LIMIT_BYTES = 32 * 1024 * 1024
const STACK_LIMIT_BYTES = 128 * 1024

// `If` returns a node with chaining methods, which JSON can't carry, so the
// guest prelude defines it instead of calling the host.
const { COMPONENT_CATALOG: _catalog, If: _if, ...builders } = Components

const PRELUDE = `(hostBuilders) => {
  const { parse, stringify } = JSON
  for (const name of Object.keys(hostBuilders)) {
    const build = hostBuilders[name]
    globalThis[name] = (...args) => parse(build(stringify(args)))
  }
  const ifNode = (branches, fallback) => Object.defineProperties(
    { type: 'if', branches, ...(fallback !== undefined ? { fallback } : {}) },
    {
      elif: { value: (condition, node) => ifNode([...branches, { condition, node }], fallback) },
      else: { value: (node) => ifNode(branches, node) },
    },
  )
  globalThis.If = (condition, node, fallback) => ifNode([{ condition, node }], fallback)
  return (value) => {
    if (typeof value?.then === 'function') {
      throw new TypeError('The expression returned a promise, but only synchronous expressions are supported')
    }
    return stringify(value)
  }
}`

let quickjs: Promise<QuickJSWASMModule> | undefined

function loadQuickJS(): Promise<QuickJSWASMModule> {
  quickjs ??= (async () => {
    const [{ newQuickJSWASMModuleFromVariant }, { default: variant }] = await Promise.all([
      import('quickjs-emscripten-core'),
      import('@jitl/quickjs-singlefile-mjs-release-sync'),
    ])
    return newQuickJSWASMModuleFromVariant(variant)
  })()
  quickjs.catch(() => { quickjs = undefined })
  return quickjs
}

type Outcome = { ok: true; json: string | undefined } | { ok: false; message: string }

function describeError(error: unknown): string {
  if (typeof error === 'object' && error !== null && 'message' in error) {
    return String(error.message)
  }
  return String(error)
}

function evaluate(module: QuickJSWASMModule, scope: Scope, code: string): Outcome {
  const runtime = scope.manage(module.newRuntime())
  runtime.setMemoryLimit(MEMORY_LIMIT_BYTES)
  runtime.setMaxStackSize(STACK_LIMIT_BYTES)
  const context = scope.manage(runtime.newContext())

  const hostBuilders = scope.manage(context.newObject())
  for (const [name, builder] of Object.entries(builders)) {
    const handle = scope.manage(context.newFunction(name, (argsJson) => {
      const args = JSON.parse(context.getString(argsJson)) as unknown[]
      const node = (builder as (...args: unknown[]) => unknown)(...args)
      return context.newString(JSON.stringify(node))
    }))
    context.setProp(hostBuilders, name, handle)
  }

  const prelude = scope.manage(context.unwrapResult(context.evalCode(PRELUDE)))
  const serialize = scope.manage(
    context.unwrapResult(context.callFunction(prelude, context.undefined, hostBuilders)),
  )

  const evaluated = scope.manage(context.evalCode(code, 'generate_ui.js'))
  if (evaluated.error) return { ok: false, message: describeError(context.dump(evaluated.error)) }

  const serialized = scope.manage(
    context.callFunction(serialize, context.undefined, evaluated.value),
  )
  if (serialized.error) return { ok: false, message: describeError(context.dump(serialized.error)) }

  return context.typeof(serialized.value) === 'string'
    ? { ok: true, json: context.getString(serialized.value) }
    : { ok: true, json: undefined }
}

/**
 * Evaluate a component expression in a QuickJS interpreter compiled to WebAssembly.
 *
 * The interpreter has its own heap and globals. Only JSON strings cross the
 * boundary in either direction, so the code never holds a reference to a host
 * object it could use to reach the Node.js process.
 */
export async function evaluateComponentExpression(code: string): Promise<unknown> {
  const { Scope } = await import('quickjs-emscripten-core')
  let loading: Promise<QuickJSWASMModule>
  let module: QuickJSWASMModule
  do {
    loading = loadQuickJS()
    module = await loading
    // Another call may have retired this interpreter while we waited for it.
  } while (loading !== quickjs)

  let outcome: Outcome
  try {
    // QuickJS only polls its interrupt handler every few thousand operations, so
    // slow built-ins could outlast it. This vm call runs only our own `run()`,
    // for the timeout: V8 stops the WebAssembly code wherever it is.
    outcome = runInNewContext(
      'run()',
      { run: () => Scope.withScope((scope) => evaluate(module, scope, code)) },
      { timeout: TIMEOUT_MS },
    ) as Outcome
  } catch (err) {
    // The interpreter stopped partway, so its heap can't be reused.
    quickjs = undefined
    if ((err as NodeJS.ErrnoException).code === 'ERR_SCRIPT_EXECUTION_TIMEOUT') throw err
    throw new Error('The expression exhausted the interpreter', { cause: err })
  }

  if (!outcome.ok) throw new Error(outcome.message)
  return outcome.json === undefined ? undefined : JSON.parse(outcome.json)
}
