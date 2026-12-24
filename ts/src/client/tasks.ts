import { ProtocolError, SdkError, SdkErrorCode, specTypeSchemas } from '@modelcontextprotocol/client'
import type {
  CallToolRequestParams,
  CallToolResult,
  ClientCapabilities,
  InputResponses,
  RequestOptions as SdkRequestOptions,
  StandardSchemaV1Sync,
} from '@modelcontextprotocol/client'
import { TASKS_EXTENSION_ID } from '@modelcontextprotocol/client/ext/tasks'
import type {
  CreateTaskResult,
  TaskInputRequest,
  TaskInputResponse,
  TasksClientExtension,
  TerminalTask,
} from '@modelcontextprotocol/client/ext/tasks'
import type { ClientHandlers } from './handlers.js'
import type { Root } from './results.js'

/** Answers the questions a running task can ask, with the same handlers as any other request. */
export interface TaskInputHandlers extends Pick<ClientHandlers, 'sampling' | 'elicitation'> {
  roots?: () => Promise<Root[]>
}

/**
 * Split the caller's opt-in from the capabilities. The SDK refuses an installed extension's
 * id in `capabilities.extensions`, because the extension advertises itself.
 */
export function takeTasksOptIn(capabilities: ClientCapabilities): { tasks: boolean; capabilities: ClientCapabilities } {
  const { [TASKS_EXTENSION_ID]: optIn, ...extensions } = capabilities.extensions ?? {}
  return optIn === undefined ? { tasks: false, capabilities } : { tasks: true, capabilities: { ...capabilities, extensions } }
}

/**
 * Call a tool, and if the server answers with a task, wait for its result.
 *
 * The caller never sees the task, so the call behaves like an ordinary one: `timeout` limits
 * all of it, a failed task throws the server's error, and giving up cancels the task.
 */
export async function callToolAndWait(
  tasks: TasksClientExtension,
  params: CallToolRequestParams,
  options: SdkRequestOptions,
  handlers: TaskInputHandlers,
  send: <T>(request: () => Promise<T>) => Promise<T> = (request) => request(),
): Promise<CallToolResult> {
  const startedAt = Date.now()
  const outcome = await send(() => tasks.callTool(params, options))
  if (outcome.kind === 'result') return outcome.result

  const remaining = options.timeout === undefined ? undefined : options.timeout - (Date.now() - startedAt)
  const task = await waitForTask(tasks, outcome.task, { signal: options.signal, remaining }, handlers, send)
  if (task.status === 'completed') return task.result as CallToolResult
  if (task.status === 'failed') throw ProtocolError.fromError(task.error.code, task.error.message, task.error.data)
  throw new SdkError(SdkErrorCode.InvalidResult, `The server cancelled the task for tool "${params.name}"`)
}

async function waitForTask(
  tasks: TasksClientExtension,
  { taskId }: CreateTaskResult,
  limits: { signal: AbortSignal | undefined; remaining: number | undefined },
  handlers: TaskInputHandlers,
  send: <T>(request: () => Promise<T>) => Promise<T>,
): Promise<TerminalTask> {
  const stop = new AbortController()
  const stopped = new Promise<never>((_, reject) => {
    stop.signal.addEventListener('abort', () => reject(stop.signal.reason), { once: true })
  })
  // The SDK rejects an aborted request with this error too.
  const onAbort = () => stop.abort(new SdkError(SdkErrorCode.RequestTimeout, String(limits.signal?.reason)))
  if (limits.signal?.aborted) onAbort()
  else limits.signal?.addEventListener('abort', onAbort, { once: true })
  const timer =
    limits.remaining === undefined
      ? undefined
      : setTimeout(() => stop.abort(new SdkError(SdkErrorCode.RequestTimeout, 'Request timed out')), limits.remaining)

  // A poll can still list a question that was just answered.
  const answered = new Set<string>()
  const finished = send(() =>
    tasks.waitFor(taskId, {
      signal: stop.signal,
      onUpdate: async (task) => {
        if (task.status !== 'input_required') return
        const questions = Object.entries(task.inputRequests).filter(([key]) => !answered.has(key))
        if (questions.length === 0) return
        const answers = await Promise.all(
          questions.map(async ([key, request]) => [key, await answerInput(request, handlers)] as const),
        )
        stop.signal.throwIfAborted()
        await send(() => tasks.update(taskId, Object.fromEntries(answers) as InputResponses, { signal: stop.signal }))
        for (const [key] of answers) answered.add(key)
      },
    }),
  )

  try {
    // An input handler does not see the signal, so do not wait for one that is still running.
    return await Promise.race([finished, stopped])
  } catch (error) {
    // Nobody can collect the result now. Do not hold up the caller or replace its error.
    stop.abort(error)
    void tasks.cancel(taskId).catch(() => {})
    throw error
  } finally {
    clearTimeout(timer)
    limits.signal?.removeEventListener('abort', onAbort)
  }
}

async function answerInput(request: TaskInputRequest, handlers: TaskInputHandlers): Promise<TaskInputResponse> {
  // The extension leaves `params` unchecked, so check them before a handler sees them.
  if (request.method === 'elicitation/create' && handlers.elicitation) {
    const { params } = parse(specTypeSchemas.ElicitRequest, request)
    return handlers.elicitation(params)
  }
  if (request.method === 'sampling/createMessage' && handlers.sampling) {
    const { params } = parse(specTypeSchemas.CreateMessageRequest, request)
    return handlers.sampling(params)
  }
  if (request.method === 'roots/list' && handlers.roots) return { roots: await handlers.roots() }
  throw new SdkError(
    SdkErrorCode.CapabilityNotSupported,
    `A task asked for input with "${request.method}", but this client has no handler for it`,
  )
}

function parse<T>(schema: StandardSchemaV1Sync<unknown, T>, request: TaskInputRequest): T {
  const parsed = schema['~standard'].validate(request)
  if (!parsed.issues) return parsed.value
  const problems = parsed.issues.map((issue) => issue.message).join('; ')
  throw new SdkError(SdkErrorCode.InvalidResult, `A task sent an invalid "${request.method}" request: ${problems}`)
}
