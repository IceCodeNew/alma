import { createAnthropic } from '@ai-sdk/anthropic';
import { createGoogleGenerativeAI } from '@ai-sdk/google';
import { createOpenAI } from '@ai-sdk/openai';
import { createOpenAICompatible } from '@ai-sdk/openai-compatible';
import type { LanguageModel } from 'ai';
import { randomUUID } from 'node:crypto';
import { wrapFetchWithGoogleThinkingLevelFallback } from './reasoning-provider-options';
import { withResponsesMessageType } from './responses-message-type';

export const OPENCODE_GO_BASE_URL = 'https://opencode.ai/inference/go/v1';
export const OPENCODE_GO_USER_AGENT = 'Alma-Desktop/1.0';
// Older endpoints still saved in provider configs. The legacy `zen/go` path
// serves Chat Completions but not Gemini's generateContent (HTTP 404), and the
// plain Zen/inference paths bill the workspace balance instead of the Go plan.
const LEGACY_OPENCODE_BASE_URLS = new Set(['https://opencode.ai/zen/go/v1', 'https://opencode.ai/zen/v1', 'https://opencode.ai/inference/v1']);

export type OpenCodeGoApiFormat = 'openai-chat' | 'openai-responses' | 'anthropic' | 'google';

export interface OpenCodeGoStoredModel {
    id: string;
    apiFormat?: OpenCodeGoApiFormat;
}

export interface OpenCodeGoCatalogModel {
    id: string;
    name: string;
    description?: string;
    apiFormat: OpenCodeGoApiFormat;
    contextWindow?: number;
    maxOutputTokens?: number;
    vision?: boolean;
    reasoning?: boolean;
    functionCalling?: boolean;
}

type UnknownRecord = Record<string, unknown>;

/**
 * Claude models on OpenCode Go are Messages-only (models.dev: provider.npm
 * "@ai-sdk/anthropic"); Chat Completions rejects them with "Model does not
 * support this protocol."
 */
const CLAUDE_MODEL_FAMILY = /^claude-/i;
const ANTHROPIC_MODEL_FAMILIES = [/^minimax-/i, /^qwen/i, CLAUDE_MODEL_FAMILY];
/**
 * Families OpenCode Go serves only through the OpenAI Responses API
 * (`POST /responses`). Mirrors models.dev, where these opencode-go entries
 * carry `provider.npm: "@ai-sdk/openai"` and opencode itself resolves them
 * with `createOpenAI(...).languageModel(id)` — Chat Completions answers
 * "Internal server error" for them.
 */
const RESPONSES_MODEL_FAMILIES = [/^muse-spark/i, /^grok-/i, /^gpt-/i];
/**
 * Gemini models on OpenCode Go speak Google's `generateContent` protocol
 * (models.dev: provider.npm "@ai-sdk/google"); Chat Completions rejects them
 * with "Model does not support this protocol."
 */
const GOOGLE_MODEL_FAMILY = /^gemini-/i;

/**
 * OpenCode Go requires a stable session ID for every conversation. Resolve it
 * once when the model is created so every request in an AI SDK tool loop uses
 * the same routing and prompt-cache affinity. Callers with a durable thread ID
 * should pass it; one-off background operations get their own isolated session.
 */
export function resolveOpenCodeGoSessionId(sessionId?: string | null): string {
    const normalized = sessionId?.trim();
    return normalized || `alma-${randomUUID()}`;
}

/** Add OpenCode Go's required routing identity to the final SDK request. */
export function createOpenCodeGoFetch(baseFetch: typeof globalThis.fetch, sessionId?: string | null): typeof globalThis.fetch {
    const resolvedSessionId = resolveOpenCodeGoSessionId(sessionId);

    return (input, init) => {
        const headers = new Headers(init?.headers);
        headers.set('x-opencode-session', resolvedSessionId);
        headers.set('user-agent', OPENCODE_GO_USER_AGENT);
        return baseFetch(input, { ...init, headers });
    };
}

function asRecord(value: unknown): UnknownRecord | undefined {
    return value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as UnknownRecord) : undefined;
}

function optionalString(value: unknown): string | undefined {
    return typeof value === 'string' && value.trim() ? value.trim() : undefined;
}

function optionalNumber(value: unknown): number | undefined {
    return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : undefined;
}

function optionalBoolean(value: unknown): boolean | undefined {
    return typeof value === 'boolean' ? value : undefined;
}

function transportHint(model: UnknownRecord): string {
    const provider = asRecord(model.provider);
    const api = asRecord(model.api);
    return [model.apiFormat, model.api_format, model.endpoint, model.npm, model.api, provider?.npm, provider?.api, api?.npm, api?.url]
        .filter(value => typeof value === 'string')
        .join(' ')
        .toLowerCase();
}

/**
 * Keep OpenCode Go traffic on the current subscription endpoint.
 *
 * The regular Zen endpoint accepts the same API key and exposes a larger model
 * catalog, but bills against the workspace balance instead of the Go plan, and
 * the legacy `zen/go` path lacks some protocols. Map those saved URLs to the
 * dedicated Go endpoint while still allowing intentional custom gateways.
 */
export function resolveOpenCodeGoBaseURL(baseURL?: string | null): string {
    const normalized = baseURL?.trim().replace(/\/+$/, '');
    if (!normalized || LEGACY_OPENCODE_BASE_URLS.has(normalized)) return OPENCODE_GO_BASE_URL;
    return normalized;
}

/**
 * Resolve the protocol used by an OpenCode Go model.
 *
 * The live catalog is authoritative when it exposes an SDK or endpoint hint.
 * The family fallback keeps older cached catalogs working: OpenCode Go currently
 * serves MiniMax and Qwen models through its Anthropic Messages endpoint and the
 * remaining model families through OpenAI-compatible Chat Completions.
 */
export function resolveOpenCodeGoApiFormat(modelId: string, metadata?: unknown): OpenCodeGoApiFormat {
    const model = asRecord(metadata);
    if (model) {
        const hint = transportHint(model);
        if (hint.includes('anthropic') || hint.includes('/messages')) return 'anthropic';
        if (hint.includes('openai-compatible') || hint.includes('chat/completions')) return 'openai-chat';
        if (hint.includes('@ai-sdk/google') || hint.includes('generatecontent')) return 'google';
        if (hint.includes('@ai-sdk/openai') || hint.includes('/responses')) return 'openai-responses';
    }

    if (ANTHROPIC_MODEL_FAMILIES.some(pattern => pattern.test(modelId))) return 'anthropic';
    if (RESPONSES_MODEL_FAMILIES.some(pattern => pattern.test(modelId))) return 'openai-responses';
    if (GOOGLE_MODEL_FAMILY.test(modelId)) return 'google';
    return 'openai-chat';
}

/** A preview can skip malformed rows. A replacement catalog must be complete. */
export function parseOpenCodeGoModels(payload: unknown, requireComplete = false): OpenCodeGoCatalogModel[] {
    const root = asRecord(payload);
    const rawModels = Array.isArray(payload) ? payload : Array.isArray(root?.data) ? root.data : Array.isArray(root?.models) ? root.models : [];

    const parsed: OpenCodeGoCatalogModel[] = [];
    const seen = new Set<string>();

    for (const rawModel of rawModels) {
        const model = asRecord(rawModel);
        const id = optionalString(model?.id) ?? optionalString(model?.model_id) ?? optionalString(model?.modelId);
        if (!model || !id) {
            if (requireComplete) return [];
            continue;
        }
        if (seen.has(id)) continue;
        seen.add(id);

        const limit = asRecord(model.limit);
        const capabilities = asRecord(model.capabilities);
        const modalities = asRecord(model.modalities);
        const inputModalities = Array.isArray(modalities?.input) ? modalities.input : [];

        parsed.push({
            id,
            name: optionalString(model.name) ?? optionalString(model.display_name) ?? optionalString(model.displayName) ?? id,
            description: optionalString(model.description),
            apiFormat: resolveOpenCodeGoApiFormat(id, model),
            contextWindow: optionalNumber(limit?.context) ?? optionalNumber(model.context_length) ?? optionalNumber(model.contextWindow),
            maxOutputTokens: optionalNumber(limit?.output) ?? optionalNumber(model.max_output_tokens) ?? optionalNumber(model.maxOutputTokens),
            vision:
                optionalBoolean(model.attachment) ??
                optionalBoolean(capabilities?.vision) ??
                (inputModalities.some(modality => modality === 'image') ? true : undefined),
            reasoning: optionalBoolean(model.reasoning) ?? optionalBoolean(capabilities?.reasoning),
            functionCalling: optionalBoolean(model.tool_call) ?? optionalBoolean(model.toolCall) ?? optionalBoolean(capabilities?.functionCalling),
        });
    }

    return parsed;
}

export function getOpenCodeGoModelApiFormat(modelId: string, availableModels?: OpenCodeGoStoredModel[]): OpenCodeGoApiFormat {
    const stored = availableModels?.find(model => model.id === modelId)?.apiFormat;
    const resolved = resolveOpenCodeGoApiFormat(modelId);
    // The live catalog carries no transport hints, so a stored 'openai-chat'
    // is only what an older Alma guessed before it knew about the Responses
    // families. Let the current heuristic upgrade it instead of making users
    // re-fetch models; an explicit 'anthropic' or 'openai-responses' stays.
    if (stored === 'openai-chat' && (resolved === 'openai-responses' || resolved === 'google')) return resolved;
    // Same for Claude, which an older Alma stored as 'openai-chat' too. Only
    // Claude: a stored 'openai-chat' on a custom Qwen/MiniMax id is honored.
    if (stored === 'openai-chat' && CLAUDE_MODEL_FAMILY.test(modelId)) return 'anthropic';
    return stored === 'anthropic' || stored === 'openai-chat' || stored === 'openai-responses' || stored === 'google' ? stored : resolved;
}

export function createOpenCodeGoLanguageModel(options: {
    apiKey: string;
    baseURL?: string | null;
    modelId: string;
    availableModels?: OpenCodeGoStoredModel[];
    fetch: typeof globalThis.fetch;
    sessionId?: string | null;
}): LanguageModel {
    const baseURL = resolveOpenCodeGoBaseURL(options.baseURL);
    const apiFormat = getOpenCodeGoModelApiFormat(options.modelId, options.availableModels);
    const fetch = createOpenCodeGoFetch(options.fetch, options.sessionId);

    if (apiFormat === 'anthropic') {
        const anthropic = createAnthropic({
            apiKey: options.apiKey,
            baseURL,
            fetch,
        });
        return anthropic(options.modelId);
    }

    if (apiFormat === 'google') {
        const google = createGoogleGenerativeAI({
            apiKey: options.apiKey,
            baseURL,
            fetch: wrapFetchWithGoogleThinkingLevelFallback(fetch),
        });
        return google(options.modelId);
    }

    if (apiFormat === 'openai-responses') {
        const openai = createOpenAI({
            apiKey: options.apiKey,
            baseURL,
            fetch: withResponsesMessageType(fetch),
        });
        return openai.responses(options.modelId);
    }

    const openCodeGo = createOpenAICompatible({
        name: 'opencode-go',
        apiKey: options.apiKey,
        baseURL,
        fetch,
    });
    return openCodeGo(options.modelId);
}
