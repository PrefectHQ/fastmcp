import { ProtocolError, SdkError, SdkErrorCode, SdkHttpError, UnauthorizedError, specTypeSchemas } from '@modelcontextprotocol/client'
import type {
  CallToolRequestParams,
  CallToolResult,
  ClientCapabilities,
  InputRequiredOptions,
  InputResponses,
  RequestOptions as SdkRequestOptions,
  StandardSchemaV1Sync,
} from '@modelcontextprotocol/client'
import { TASKS_EXTENSION_ID, TasksClientExtension } from '@modelcontextprotocol/client/ext/tasks'
import type { TaskInputRequest, TaskInputRequests, TaskInputResponse, TerminalTask } from '@modelcontextprotocol/client/ext/tasks'
import type { ClientHandlers } from './handlers.js'
import type { Root } from './results.js'

/** The first wait between polls. It doubles up to the server's interval, so a quick tool returns quickly. */
const FIRST_POLL_DELAY_MS = 20
/** The longest wait between polls when the server does not suggest one. */
const DEFAULT_POLL_INTERVAL_MS = 5000
/** How many polls in a row may fail in transit before the call fails. The waits between them add up to about 15 seconds. */
const MAX_FAILED_POLLS = 4
/** The SDK's default for `inputRequired.maxRounds`. */
const DEFAULT_MAX_ROUNDS = 10
/** How long `close()` waits for the server to confirm that tasks are cancelled. */
const CANCEL_GRACE_MS = 1000

export interface TaskCallerOptions {
  /** Answers the questions a running task can ask, with the same handlers as any other request. */
  handlers: Pick<ClientHandlers, 'sampling' | 'elicitation'> & { roots?: () => Promise<Root[]> }
  inputRequired?: InputRequiredOptions
  /** Wraps every request, so the client can sign in again when one is refused. */
  send?: <T>(request: () => Promise<T>) => Promise<T>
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
 * Calls tools on one connection, and waits for the result when the server answers with a task.
 *
 * The caller never sees the task, so the call behaves like an ordinary one: `timeout` limits
 * all of it, a failed task throws the server's error, and giving up cancels the task.
 */
export class TaskCaller {
  readonly extension = new TasksClientExtension()
  private readonly _send: <T>(request: () => Promise<T>) => Promise<T>
  private readonly _waits = new Set<AbortController>()
  private readonly _cancels = new Set<Promise<void>>()

  constructor(private readonly _options: TaskCallerOptions) {
    this._send = _options.send ?? ((request) => request())
  }

  async callTool(params: CallToolRequestParams, options: SdkRequestOptions): Promise<CallToolResult> {
    const startedAt = Date.now()
    const outcome = await this._send(() => this.extension.callTool(params, options))
    if (outcome.kind === 'result') return outcome.result

    const timeLeft = options.timeout === undefined ? undefined : options.timeout - (Date.now() - startedAt)
    const task = await this._waitUnlessStopped(outcome.task.taskId, options.signal, timeLeft)
    if (task.status === 'completed') {
      const { resultType: _resultType, ...result } = task.result as CallToolResult & { resultType?: string }
      return result
    }
    if (task.status === 'failed') throw ProtocolError.fromError(task.error.code, task.error.message, task.error.data)
    throw new SdkError(SdkErrorCode.InvalidResult, `The server cancelled the task for tool "${params.name}"`)
  }

  /** End every call that is still waiting, and cancel its task while the connection is open. */
  async close(): Promise<void> {
    for (const wait of this._waits) wait.abort(new SdkError(SdkErrorCode.ConnectionClosed, 'Connection closed'))
    // Each waiting call sends its cancel as it rejects, which takes one turn of the event loop.
    if (this._waits.size > 0) await delay(0)
    if (this._cancels.size > 0) await Promise.race([Promise.all(this._cancels), delay(CANCEL_GRACE_MS)])
  }

  private async _waitUnlessStopped(taskId: string, signal: AbortSignal | undefined, timeLeft: number | undefined): Promise<TerminalTask> {
    const stop = new AbortController()
    this._waits.add(stop)
    const stopped = new Promise<never>((_, reject) => {
      stop.signal.addEventListener('abort', () => reject(stop.signal.reason), { once: true })
    })
    // The SDK rejects an aborted request with this error too.
    const onAbort = () => stop.abort(new SdkError(SdkErrorCode.RequestTimeout, String(signal?.reason)))
    if (signal?.aborted) onAbort()
    else signal?.addEventListener('abort', onAbort, { once: true })
    const timer =
      timeLeft === undefined
        ? undefined
        : setTimeout(() => stop.abort(new SdkError(SdkErrorCode.RequestTimeout, 'Request timed out')), timeLeft)

    try {
      // An input handler does not see the signal, so do not wait for one that is still running.
      return await Promise.race([this._wait(taskId, stop.signal), stopped])
    } catch (error) {
      stop.abort(error)
      // A refused sign-in would refuse the cancel too, and ask the user to sign in again.
      if (!(error instanceof UnauthorizedError)) this._cancel(taskId)
      throw error
    } finally {
      clearTimeout(timer)
      signal?.removeEventListener('abort', onAbort)
      this._waits.delete(stop)
    }
  }

  /** Nobody can collect the result now. This does not hold up the caller or replace its error. */
  private _cancel(taskId: string): void {
    const cancel = this.extension.cancel(taskId).catch(() => {}).finally(() => this._cancels.delete(cancel))
    this._cancels.add(cancel)
  }

  private async _wait(taskId: string, signal: AbortSignal): Promise<TerminalTask> {
    // A poll can still list a question that was just answered.
    const answered = new Set<string>()
    let rounds = 0
    let failedPolls = 0
    let backoff = FIRST_POLL_DELAY_MS
    for (;;) {
      let task
      try {
        task = await this._send(() => this.extension.get(taskId, { signal }))
        failedPolls = 0
      } catch (error) {
        // The task keeps running when a poll gets lost, and asking again is safe.
        if (signal.aborted || !isLostInTransit(error) || ++failedPolls > MAX_FAILED_POLLS) throw error
        await delay(FIRST_POLL_DELAY_MS * 5 ** failedPolls, signal)
        continue
      }

      if (task.status === 'completed' || task.status === 'failed' || task.status === 'cancelled') return task
      if (task.status === 'input_required') {
        const questions = Object.entries(task.inputRequests).filter(([key]) => !answered.has(key))
        if (questions.length > 0) {
          this._checkRounds(++rounds)
          const answers = await this._answer(Object.fromEntries(questions))
          signal.throwIfAborted()
          await this._send(() => this.extension.update(taskId, answers, { signal }))
          for (const [key] of questions) answered.add(key)
          backoff = FIRST_POLL_DELAY_MS
        }
      }
      await delay(Math.min(backoff, task.pollIntervalMs ?? DEFAULT_POLL_INTERVAL_MS), signal)
      backoff *= 2
    }
  }

  /** Apply the client's `inputRequired` options, with the errors the SDK uses outside tasks. */
  private _checkRounds(round: number): void {
    const { autoFulfill = true, maxRounds = DEFAULT_MAX_ROUNDS } = this._options.inputRequired ?? {}
    if (!autoFulfill) {
      throw new SdkError(SdkErrorCode.UnsupportedResultType, 'A task asked for input, and inputRequired.autoFulfill is off')
    }
    if (round > maxRounds) {
      throw new SdkError(SdkErrorCode.InputRequiredRoundsExceeded, `A task still asked for input after ${maxRounds} rounds (inputRequired.maxRounds)`)
    }
  }

  private async _answer(requests: TaskInputRequests): Promise<InputResponses> {
    const answers = await Promise.all(
      Object.entries(requests).map(async ([key, request]) => [key, await this._answerOne(request)] as const),
    )
    return Object.fromEntries(answers) as InputResponses
  }

  private async _answerOne(request: TaskInputRequest): Promise<TaskInputResponse> {
    const { handlers } = this._options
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
}

/** True when a request may not have reached the server, or the server was briefly unable to answer. */
function isLostInTransit(error: unknown): boolean {
  if (error instanceof SdkHttpError) return error.status !== undefined && (error.status >= 500 || error.status === 429)
  if (error instanceof SdkError) return error.code === SdkErrorCode.RequestTimeout
  // What `fetch()` throws when the connection fails.
  return error instanceof TypeError
}

function parse<T>(schema: StandardSchemaV1Sync<unknown, T>, request: TaskInputRequest): T {
  const parsed = schema['~standard'].validate(request)
  if (!parsed.issues) return parsed.value
  const problems = parsed.issues.map((issue) => issue.message).join('; ')
  throw new SdkError(SdkErrorCode.InvalidResult, `A task sent an invalid "${request.method}" request: ${problems}`)
}

function delay(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(signal.reason)
    const onAbort = () => {
      clearTimeout(timer)
      reject(signal?.reason)
    }
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    signal?.addEventListener('abort', onAbort, { once: true })
  })
}
