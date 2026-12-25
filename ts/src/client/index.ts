export type {
  CallToolResult,
  CompletionResult,
  Tool,
  Resource,
  ResourceTemplate,
  ResourceContents,
  TextResourceContents,
  BlobResourceContents,
  Prompt,
  PromptArgument,
  PromptMessage,
  GetPromptResult,
  SamplingMessage,
  CreateMessageResult,
  CreateMessageResultWithTools,
  AnySamplingResult,
  CreateMessageRequestParams,
  ModelPreferences,
  ToolUseContent,
  ToolResultContent,
  ToolChoice,
  LoggingLevel,
  ContentBlock,
  ElicitRequestParams,
  ElicitResult,
  Root,
} from './results.js'

export type {
  LogMessage,
  LogHandler,
  ProgressHandler,
  SamplingHandler,
  ElicitationHandler,
  ResourceUpdateHandler,
  ListChangedHandler,
  ClientHandlers,
} from './handlers.js'
export { defaultLogHandler, defaultProgressHandler } from './handlers.js'

export type { ClientCapabilities } from '@modelcontextprotocol/client'

export type {
  RequestOptions,
  CacheableRequestOptions,
  CallToolOptions,
  IToolsClient,
  IResourcesClient,
  IPromptsClient,
  IClient,
} from './interfaces.js'

export type {
  OAuthToken,
  KeyValueStore,
  OAuthOptions,
  AsyncHeaderAuth,
  ClientCredentialsOptions,
  ClientSecretCredentialsOptions,
  PrivateKeyJwtCredentialsOptions,
  ClientSecretAuthMethod,
  AssertionSource,
  JwtBearerOptions,
  EnterpriseManagedOptions,
} from './auth.js'
export {
  OAuth,
  BearerAuth,
  ClientCredentials,
  JwtBearerAuth,
  EnterpriseManagedAuth,
  InMemoryStore,
  FileTokenStorage,
} from './auth.js'

export { LocalStorageStore, IndexedDBStore } from './browser-stores.js'
export { AuthorizationRequiredError, BrowserOAuth, handleOAuthCallback } from './browser-oauth.js'
export type { BrowserOAuthOptions } from './browser-oauth.js'

export type {
  McpServerLike,
  McpServerEntry,
  McpServerValue,
  McpConfig,
  ClientTransportInput,
} from './transports.js'
export { StdioTransport } from './transports.js'

export type { ClientOptions, ClientDefaultOptions, RootInput, RootsValue } from './options.js'
export { Client, ToolCallError } from './client.js'

export type { Skill, SkillContents, SkillFile, SkillFrontmatter } from './results.js'
export { SKILLS_EXTENSION_ID } from '@modelcontextprotocol/client/ext/skills'

export type {
  EventDescriptor,
  EventOccurrence,
  EventSubscription,
  SubscribeOptions as SubscribeEventsOptions,
} from '@modelcontextprotocol/client/ext/events'
export { EVENTS_EXTENSION_ID, EventsError } from '@modelcontextprotocol/client/ext/events'

export { TASKS_EXTENSION_ID } from '@modelcontextprotocol/client/ext/tasks'

export type { MultiServerOptions } from './multi-server.js'
export { MultiServerClient } from './multi-server.js'

export type { ToolRoute } from './client-group.js'
export { ClientGroup } from './client-group.js'

export type { Result } from './utils.js'
export { toResult } from './utils.js'

export type {
  SamplingAdapter,
  SamplingAdapterOptions,
  ModelSelector,
  OnTokenCallback,
  GenericCompletionFn,
  GenericCompletionParams,
} from './sampling/index.js'
export {
  GenericSamplingAdapter,
  AnthropicSamplingAdapter,
  OpenAISamplingAdapter,
  GoogleSamplingAdapter,
} from './sampling/index.js'
