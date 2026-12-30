import type { UIMessage } from 'ai';
import type { Disposable } from './types';
import { AsyncLocalStorage } from 'node:async_hooks';
import { threadIdOf, withheldForIsolation } from './isolation';
import { redactDenialReason } from '../tools/secretRedaction';

/**
 * The thread the hook being handled is about, for what a handler does in it
 * (and in the timers and promises it starts): a status bar item set from
 * thread.activated or a reply belongs to that thread, so a split pane beside
 * it doesn't show it as its own (Discord: tangcuyu).
 */
const hookThread = new AsyncLocalStorage<string | undefined>();

export function currentHookThread(): string | undefined {
    return hookThread.getStore();
}

/** Run fn as about a thread, as a hook handler for it is: a click in its conversation. */
export function runForThread<T>(threadId: string | undefined, fn: () => T): T {
    return hookThread.run(threadId, fn);
}

// ============================================================================
// Hook Input/Output Types
// ============================================================================

export interface ChatMessageWillSendInput {
    threadId: string;
    /** The text content of the user's message (concatenation of all text parts) */
    content: string;
    /**
     * The full structured parts of the user's message — text parts plus file
     * parts (attachments/images, `{ type: 'file', mediaType, url, filename }`).
     * Read this to inspect attachments; return a modified `parts` array from the
     * hook output to fully rewrite the outgoing message (e.g. add/strip files).
     */
    parts: UIMessage['parts'];
    model: string;
    providerId: string;
}

export interface ChatMessageWillSendOutput {
    /**
     * Modified text content (if undefined, original content is used). Applied to
     * the message's text parts only — file/attachment parts are preserved.
     * Ignored when `parts` is also returned.
     */
    content?: string;
    /**
     * Fully modified parts array (text + file/attachment parts). Takes precedence
     * over `content` when provided, replacing the outgoing message's parts wholesale.
     */
    parts?: UIMessage['parts'];
    cancel?: boolean;
}

export interface ChatMessageDidReceiveInput {
    threadId: string;
    message: UIMessage;
    model: string;
    providerId: string;
    response: {
        content: string;
        usage?: {
            promptTokens: number;
            completionTokens: number;
            totalTokens: number;
            cachedInputTokens?: number;
            cacheWriteInputTokens?: number;
        };
        /**
         * Raw finish reason exactly as the provider returned it (e.g. "end_turn",
         * "stop", "MAX_TOKENS"). Undefined when the provider doesn't expose one
         * (e.g. some ACP/proxy providers) — never fabricated.
         */
        finishReason?: string;
        /** AI SDK's normalized finish reason ("stop" | "length" | "tool-calls" | "error" | ...). */
        finishReasonNormalized?: string;
        /**
         * Provider response id (e.g. Anthropic "msg_…", OpenAI "chatcmpl-…").
         * Undefined for providers that don't surface one.
         */
        providerResponseId?: string;
    };
    /** Pricing info for the model (costs per million tokens in USD) */
    pricing?: {
        input?: number;
        output?: number;
        cacheRead?: number;
        cacheWrite?: number;
    };
}

export interface ChatMessageDidReceiveOutput {
    response?: ChatMessageDidReceiveInput['response'];
}

/**
 * Fired when a sub-agent (Task tool) model turn finishes, carrying the parent
 * linkage needed to stitch a trace tree. This is the sub-agent counterpart to
 * `chat.message.didReceive`, which only fires for top-level turns.
 *
 * Scope: emitted for the built-in (streamText) sub-agent executor. ACP / Claude
 * Code coder sub-agents run through a different path and don't emit this yet.
 * Observe-only — handlers can't mutate the turn.
 */
export interface ChatSubagentDidCompleteInput {
    /** Sub-agent task id. The internal session marker is `subagent:${taskId}`. */
    taskId: string;
    /** Thread the sub-agent ran under (the parent thread). */
    threadId: string;
    /** Whether the task finished successfully (false on error / abort). */
    success: boolean;
    /** Final assistant message of the sub-agent turn, when one was produced. */
    message?: UIMessage;
    /** Resolved model string (providerId:modelId) if the task pinned one. */
    model?: string;
    /** Provider id parsed from the task's pinned model, if any. */
    providerId?: string;
    /** Parent linkage for building the trace tree. */
    parent: {
        /** `subagent:${taskId}` — the sessionId marker used internally. */
        sessionId: string;
        /** toolCallId of the parent Task tool-call that spawned this sub-agent. */
        toolCallId?: string;
        /** Parent thread id. */
        threadId?: string;
        /** Parent assistant message id that hosts the Task tool-call. */
        messageId?: string;
    };
    response: {
        content: string;
        /** Raw provider finish reason; undefined if unavailable. Never fabricated. */
        finishReason?: string;
        /** AI SDK normalized finish reason. */
        finishReasonNormalized?: string;
        /** Provider response id; undefined if unavailable. */
        providerResponseId?: string;
        usage?: {
            promptTokens: number;
            completionTokens: number;
            totalTokens: number;
            cachedInputTokens?: number;
        };
    };
}

export interface ChatSystemTransformInput {
    threadId: string;
    /** The prompt as the handlers before this one left it. */
    systemPrompt: string;
    model: string;
    providerId?: string;
}

export interface ChatSystemTransformOutput {
    systemPrompt?: string;
}

export interface ChatParamsTransformInput {
    threadId?: string;
    model: string;
    providerId?: string;
    /** maxTokens is the model's own limit; a chat sends no temperature, topP or topK unless a handler sets one. */
    params: {
        temperature?: number;
        maxTokens?: number;
        topP?: number;
        topK?: number;
    };
}

export interface ChatParamsTransformOutput {
    params?: ChatParamsTransformInput['params'];
}

export interface ToolWillExecuteInput {
    tool: string;
    args: Record<string, unknown>;
    context: {
        threadId: string;
        messageId: string;
        sessionId?: string;
    };
}

export interface ToolWillExecuteOutput {
    args?: Record<string, unknown>;
    cancel?: boolean;
    /** Human-readable context for the agent when a hook cancels execution. */
    reason?: string;
}

export interface ToolDidExecuteInput {
    tool: string;
    args: Record<string, unknown>;
    result: unknown;
    duration: number;
    context: {
        threadId: string;
        messageId: string;
        sessionId?: string;
    };
}

export interface ToolDidExecuteOutput {
    result?: unknown;
}

export interface ToolOnErrorInput {
    tool: string;
    args: Record<string, unknown>;
    error: Error;
    duration: number;
    context: {
        threadId: string;
        messageId: string;
        sessionId?: string;
    };
}

export interface ToolOnErrorOutput {
    result?: unknown;
    rethrow?: boolean;
}

export interface PermissionRequestInput {
    permission: string;
    pluginId: string;
    context?: {
        description?: string;
        resource?: string;
    };
}

export interface PermissionRequestOutput {
    decision?: 'allow' | 'deny' | 'ask';
}

export interface ArtifactWillRenderInput {
    artifact: {
        id: string;
        content: string;
        mimeType: string;
        title?: string;
    };
}

export interface ArtifactWillRenderOutput {
    artifact?: ArtifactWillRenderInput['artifact'];
    renderer?: string;
}

export interface ThemeWillChangeInput {
    from: string;
    to: string;
}

export interface ThemeWillChangeOutput {
    theme?: string;
}

export interface AppReadyInput {
    version: string;
}

export interface AppWillQuitInput {
    // empty
}

export interface AppWillQuitOutput {
    cancel?: boolean;
}

export interface ThreadCreatedInput {
    threadId: string;
    title: string;
    model?: string;
}

export interface ThreadDeletedInput {
    threadId: string;
}

export interface ThreadActivatedInput {
    threadId: string;
    title?: string;
    model?: string;
    providerId?: string;
    usage?: {
        promptTokens: number;
        completionTokens: number;
        totalTokens: number;
        cachedInputTokens?: number;
        cacheWriteInputTokens?: number;
    };
    /** Pricing info for the model (costs per million tokens in USD) */
    pricing?: {
        input?: number;
        output?: number;
        cacheRead?: number;
        cacheWrite?: number;
    };
}

export interface ProviderAuthenticateInput {
    providerId: string;
    method: 'api-key' | 'oauth';
}

export interface ProviderAuthenticateOutput {
    credentials?: {
        apiKey?: string;
        accessToken?: string;
        refreshToken?: string;
    };
}

export interface ProviderModelsTransformInput {
    providerId: string;
    models: Array<{
        id: string;
        name: string;
    }>;
}

export interface ProviderModelsTransformOutput {
    models?: ProviderModelsTransformInput['models'];
}

// ============================================================================
// Hook Definitions
// ============================================================================

export interface HookDefinitions {
    // Chat lifecycle hooks
    'chat.message.willSend': {
        input: ChatMessageWillSendInput;
        output: ChatMessageWillSendOutput;
    };
    'chat.message.didReceive': {
        input: ChatMessageDidReceiveInput;
        output: ChatMessageDidReceiveOutput;
    };
    'chat.subagent.didComplete': {
        input: ChatSubagentDidCompleteInput;
        output: void;
    };
    'chat.system.transform': {
        input: ChatSystemTransformInput;
        output: ChatSystemTransformOutput;
    };
    'chat.params.transform': {
        input: ChatParamsTransformInput;
        output: ChatParamsTransformOutput;
    };

    // Tool lifecycle hooks
    'tool.willExecute': {
        input: ToolWillExecuteInput;
        output: ToolWillExecuteOutput;
    };
    'tool.didExecute': {
        input: ToolDidExecuteInput;
        output: ToolDidExecuteOutput;
    };
    'tool.onError': {
        input: ToolOnErrorInput;
        output: ToolOnErrorOutput;
    };

    // Permission hooks
    'permission.request': {
        input: PermissionRequestInput;
        output: PermissionRequestOutput;
    };

    // UI hooks
    'artifact.willRender': {
        input: ArtifactWillRenderInput;
        output: ArtifactWillRenderOutput;
    };
    'theme.willChange': {
        input: ThemeWillChangeInput;
        output: ThemeWillChangeOutput;
    };

    // Lifecycle hooks
    'app.ready': {
        input: AppReadyInput;
        output: void;
    };
    'app.willQuit': {
        input: AppWillQuitInput;
        output: AppWillQuitOutput;
    };
    'thread.created': {
        input: ThreadCreatedInput;
        output: void;
    };
    'thread.deleted': {
        input: ThreadDeletedInput;
        output: void;
    };
    'thread.activated': {
        input: ThreadActivatedInput;
        output: void;
    };

    // Provider hooks
    'provider.authenticate': {
        input: ProviderAuthenticateInput;
        output: ProviderAuthenticateOutput;
    };
    'provider.models.transform': {
        input: ProviderModelsTransformInput;
        output: ProviderModelsTransformOutput;
    };
}

export type HookName = keyof HookDefinitions;

export type HookHandler<T extends HookName> = (
    input: HookDefinitions[T]['input'],
    output: HookDefinitions[T]['output'] extends void ? undefined : HookDefinitions[T]['output']
) => Promise<void> | void;

export interface HookRegistration<T extends HookName = HookName> {
    pluginId: string;
    hookName: T;
    handler: HookHandler<T>;
    priority: number;
}

// ============================================================================
// Plugin Hooks Registry
// ============================================================================

// Handlers share output.cancel. A later handler must set it itself to replace a denial reason.
function trackToolDenial(output: ToolWillExecuteOutput) {
    let inheritedCancel = output.cancel === true;
    const previous = inheritedCancel ? output.reason : undefined;
    return {
        output: inheritedCancel
            ? new Proxy(output, {
                  set(target, key, value) {
                      if (key === 'cancel') inheritedCancel = false;
                      return Reflect.set(target, key, value);
                  },
              })
            : output,
        finish() {
            const reason = !inheritedCancel && typeof output.reason === 'string' ? output.reason.trim() : '';
            // The next handler can read the denial before the tool constructs its error.
            if (output.cancel === true && reason) output.reason = redactDenialReason(reason);
            else if (output.cancel === true && previous) output.reason = previous;
            else delete output.reason;
        },
    };
}

class PluginHooksRegistry {
    private hooks: Map<HookName, HookRegistration[]> = new Map();

    /**
     * Register a hook handler
     */
    register<T extends HookName>(pluginId: string, hookName: T, handler: HookHandler<T>, options?: { priority?: number }): Disposable {
        const registration: HookRegistration<T> = {
            pluginId,
            hookName,
            handler,
            priority: options?.priority ?? 0,
        };

        if (!this.hooks.has(hookName)) {
            this.hooks.set(hookName, []);
        }

        const hooks = this.hooks.get(hookName)!;
        hooks.push(registration as unknown as HookRegistration);
        // Sort by priority (higher first)
        hooks.sort((a, b) => b.priority - a.priority);

        console.log(`[Plugins] Registered hook: ${hookName} for plugin ${pluginId}`);

        return {
            dispose: () => {
                const idx = hooks.indexOf(registration as unknown as HookRegistration);
                if (idx !== -1) {
                    hooks.splice(idx, 1);
                    console.log(`[Plugins] Unregistered hook: ${hookName} for plugin ${pluginId}`);
                }
            },
        };
    }

    /**
     * Unregister all hooks for a plugin
     */
    unregisterPlugin(pluginId: string): void {
        for (const [hookName, registrations] of this.hooks.entries()) {
            const filtered = registrations.filter(r => r.pluginId !== pluginId);
            if (filtered.length !== registrations.length) {
                this.hooks.set(hookName, filtered);
                console.log(`[Plugins] Unregistered ${registrations.length - filtered.length} hooks for ${hookName}`);
            }
        }
    }

    /**
     * Trigger a hook with input/output
     */
    async trigger<T extends HookName>(
        hookName: T,
        input: HookDefinitions[T]['input'],
        output?: HookDefinitions[T]['output']
    ): Promise<HookDefinitions[T]['output']> {
        const registrations = this.hooks.get(hookName) || [];

        if (registrations.length === 0 || withheldForIsolation(hookName, input)) {
            return output as HookDefinitions[T]['output'];
        }

        console.log(`[Plugins] Triggering hook: ${hookName} with ${registrations.length} handlers`);

        for (const registration of registrations) {
            const denial = hookName === 'tool.willExecute' && output ? trackToolDenial(output as ToolWillExecuteOutput) : undefined;
            try {
                // eslint-disable-next-line @typescript-eslint/no-explicit-any
                await hookThread.run(threadIdOf(input), () => registration.handler(input, (denial?.output ?? output) as any));
            } catch (error) {
                console.error(`[Plugins] Error in hook handler for ${hookName} (plugin: ${registration.pluginId}):`, error);
            }
            denial?.finish();
        }

        return output as HookDefinitions[T]['output'];
    }

    /**
     * Trigger a hook for one plugin's handlers only: what a plugin activated
     * after the event missed (thread.activated for the conversation already open).
     */
    async triggerFor<T extends HookName>(pluginId: string, hookName: T, input: HookDefinitions[T]['input']): Promise<void> {
        if (withheldForIsolation(hookName, input)) return;
        for (const registration of this.hooks.get(hookName) || []) {
            if (registration.pluginId !== pluginId) continue;
            try {
                // eslint-disable-next-line @typescript-eslint/no-explicit-any
                await hookThread.run(threadIdOf(input), () => registration.handler(input, undefined as any));
            } catch (error) {
                console.error(`[Plugins] Error in hook handler for ${hookName} (plugin: ${registration.pluginId}):`, error);
            }
        }
    }

    /**
     * Trigger a hook for every handler but one plugin's: app.ready when the
     * Go server already ran hooks.json's rules for it (server-go PLAN.md G52).
     */
    async triggerExcept<T extends HookName>(pluginId: string, hookName: T, input: HookDefinitions[T]['input']): Promise<void> {
        const registrations = (this.hooks.get(hookName) || []).filter(r => r.pluginId !== pluginId);
        if (registrations.length === 0 || withheldForIsolation(hookName, input)) return;
        console.log(`[Plugins] Triggering hook: ${hookName} with ${registrations.length} handlers`);
        for (const registration of registrations) {
            try {
                // eslint-disable-next-line @typescript-eslint/no-explicit-any
                await hookThread.run(threadIdOf(input), () => registration.handler(input, undefined as any));
            } catch (error) {
                console.error(`[Plugins] Error in hook handler for ${hookName} (plugin: ${registration.pluginId}):`, error);
            }
        }
    }

    /**
     * Get all registered hooks for a hook name
     */
    getHooks(hookName: HookName): HookRegistration[] {
        return this.hooks.get(hookName) || [];
    }

    /**
     * Get all registered hooks for a plugin
     */
    getPluginHooks(pluginId: string): HookRegistration[] {
        const result: HookRegistration[] = [];
        for (const registrations of this.hooks.values()) {
            result.push(...registrations.filter(r => r.pluginId === pluginId));
        }
        return result;
    }

    /**
     * Clear all hooks
     */
    clear(): void {
        this.hooks.clear();
        console.log('[Plugins] Cleared all hooks');
    }
}

// Singleton instance
export const pluginHooks = new PluginHooksRegistry();

// ============================================================================
// Helper functions for hook triggering
// ============================================================================

/**
 * Helper to trigger a hook and check for cancellation
 */
export async function triggerWithCancel<T extends HookName>(
    hookName: T,
    input: HookDefinitions[T]['input']
): Promise<{ cancelled: boolean; output: HookDefinitions[T]['output'] }> {
    const output = {} as HookDefinitions[T]['output'];
    await pluginHooks.trigger(hookName, input, output);

    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    const cancelled = (output as any)?.cancel === true;
    return { cancelled, output };
}

/**
 * Helper to trigger a transform hook
 */
export async function triggerTransform<T extends HookName>(
    hookName: T,
    input: HookDefinitions[T]['input'],
    initialOutput: HookDefinitions[T]['output']
): Promise<HookDefinitions[T]['output']> {
    return pluginHooks.trigger(hookName, input, initialOutput);
}
