import { InMemoryTaskStore, TasksExtension } from '@modelcontextprotocol/server/ext/tasks'
import type { TaskHandle } from '@modelcontextprotocol/server/ext/tasks'
import { ProtocolError, ProtocolErrorCode, isInputRequiredResult } from '@modelcontextprotocol/server'
import type { CallToolResult, InputRequests, InputResponses, Result, ServerContext } from '@modelcontextprotocol/server'
import { createHash } from 'node:crypto'
import { setTimeout as sleep } from 'node:timers/promises'

/**
 * How a tool runs as a task.
 *
 * @experimental Tasks may change in a minor release while the MCP extension settles.
 */
export interface TaskOptions {
  /** How often clients should ask for the task's status, in milliseconds. Defaults to 5000. */
  pollIntervalMs?: number
  /**
   * How long the server keeps the task and its result after it starts, in milliseconds. A task
   * that is still running then is stopped. Defaults to one hour; `null` keeps it until the server closes.
   */
  ttlMs?: number | null
}

/** The SDK keeps a task for 24 hours by default, which is a long time to hold every result in memory. */
const DEFAULT_TTL_MS = 60 * 60 * 1000

/** The pause before calling a tool again when it returned only `requestState`, as the SDK does. */
const STATE_ONLY_PAUSE_MS = 250

/** Runs `tools/call` requests in the background of this process and keeps their results in memory. */
export class TaskRunner {
  private readonly _store = new InMemoryTaskStore()
  /** Serves `tasks/get`, `tasks/update` and `tasks/cancel`. */
  readonly extension = new TasksExtension(this._store, { principal: taskOwner })

  /** Start `call` in the background and return the task that the client polls. */
  async start(sdkCtx: ServerContext, options: TaskOptions, call: (sdkCtx: ServerContext) => Promise<Result>): Promise<Result> {
    // Work whose caller is already gone would run with nobody able to stop it.
    sdkCtx.mcpReq.signal.throwIfAborted()
    const ttlMs = options.ttlMs === undefined ? DEFAULT_TTL_MS : options.ttlMs
    const task = await this.extension.create(sdkCtx, { ...options, ttlMs })
    void this._run(this._store.handle(task.taskId), sdkCtx, call)
    return task
  }

  /** Stop every running task and forget all results. */
  close(): void {
    this._store.close()
  }

  private async _run(handle: TaskHandle, sdkCtx: ServerContext, call: (sdkCtx: ServerContext) => Promise<Result>): Promise<void> {
    // Settling a task that was cancelled or expired does nothing, so neither outcome needs a check.
    try {
      await handle.complete(await this._callUntilDone(handle, taskContext(sdkCtx, handle), call))
    } catch (error) {
      await handle.fail(
        error instanceof ProtocolError
          ? { code: error.code, message: error.message, data: error.data }
          : { code: ProtocolErrorCode.InternalError, message: error instanceof Error ? error.message : String(error) },
      )
    }
  }

  /** Call the tool again with the client's answers for as long as it returns `inputRequired(...)`. */
  private async _callUntilDone(handle: TaskHandle, sdkCtx: ServerContext, call: (sdkCtx: ServerContext) => Promise<Result>): Promise<CallToolResult> {
    const usedKeys = new Set<string>()
    let result = await call(sdkCtx)
    while (isInputRequiredResult(result)) {
      handle.signal.throwIfAborted()
      const { inputRequests = {}, requestState } = result
      const hasQuestions = Object.keys(inputRequests).length > 0
      const inputResponses = hasQuestions ? await askClient(handle, inputRequests, usedKeys) : undefined
      if (!hasQuestions) await sleep(STATE_ONLY_PAUSE_MS, undefined, { signal: handle.signal })
      result = await call({
        ...sdkCtx,
        mcpReq: { ...sdkCtx.mcpReq, inputResponses, requestState: <T>() => requestState as T | undefined },
      })
    }
    return result as CallToolResult
  }
}

/**
 * Who may read, answer and cancel a task: the user the token names. A client ID alone can
 * stand for an application with many users, so without a subject only the same token will do.
 */
function taskOwner(sdkCtx: ServerContext): string | undefined {
  const auth = sdkCtx.http?.authInfo
  if (!auth) return undefined
  const { iss, sub } = auth.extra ?? {}
  if (sub) return JSON.stringify([auth.clientId, iss, sub])
  return createHash('sha256').update(auth.token).digest('hex')
}

/** Ask through `tasks/get` and wait for `tasks/update`. A key may be used once per task, but a tool can ask the same question again. */
async function askClient(handle: TaskHandle, requests: InputRequests, usedKeys: Set<string>): Promise<InputResponses> {
  const names = new Map<string, string>()
  for (const key of Object.keys(requests)) {
    let name = key
    for (let round = 2; usedKeys.has(name); round++) name = `${key}-${round}`
    usedKeys.add(name)
    names.set(key, name)
  }
  const responses = await handle.requireInput(Object.fromEntries([...names].map(([key, name]) => [name, requests[key]!])))
  return Object.fromEntries([...names].map(([key, name]) => [key, responses[name]!]))
}

/**
 * The request's context, for a tool that outlives the request. The response is already sent,
 * so progress becomes the task's status, other notifications have nowhere to go, and the
 * signal follows the task.
 */
function taskContext(sdkCtx: ServerContext, handle: TaskHandle): ServerContext {
  return {
    ...sdkCtx,
    mcpReq: {
      ...sdkCtx.mcpReq,
      _meta: { ...sdkCtx.mcpReq._meta, progressToken: handle.taskId },
      signal: handle.signal,
      log: async () => {},
      notify: async (notification) => {
        if (notification.method !== 'notifications/progress') return
        const { progress, total, message } = notification.params as { progress: number; total?: number; message?: string }
        await handle.status(message ?? (total === undefined ? String(progress) : `${progress}/${total}`))
      },
    },
  }
}
