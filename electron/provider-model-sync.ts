import type { CatalogResponses } from './catalog-http';
import { isDeepStrictEqual } from 'node:util';
import type { StoredProviderModel } from './database-schema';

/** Delay after server startup before the first provider catalog refresh. */
export const PROVIDER_MODEL_SYNC_INITIAL_DELAY_MS = 20_000;
/** Period between complete provider catalog refreshes. */
export const PROVIDER_MODEL_SYNC_INTERVAL_MS = 10 * 60 * 1000;
/** Delay before an enabled provider changed notification is coalesced. */
export const PROVIDER_MODEL_SYNC_CHANGED_DELAY_MS = 1_000;

type SyncProvider = { id: string; keepFirst?: boolean; type?: string; enabled?: boolean | null; revision?: string | number | null };

type ProviderModelSyncState = {
    provider: SyncProvider;
    existing: ModelCatalog;
};

type ModelCatalog = StoredProviderModel[];

const providerLocks = new Map<string, Promise<void>>();
let activeScheduler: ProviderModelSyncScheduler | undefined;
const backgroundReads = new Map<string, symbol>();

/** A successful manual fetch supersedes older reads even when it needed no database write. */
export function manualCatalogFetched(providerId: string): void {
    backgroundReads.delete(providerId);
}

/** Serialize manual work and background commits for one provider without blocking others. */
export async function withProviderModelSyncLock<T>(providerId: string, work: () => Promise<T>): Promise<T> {
    const previous = providerLocks.get(providerId) ?? Promise.resolve();
    let release!: () => void;
    const current = new Promise<void>(resolve => {
        release = resolve;
    });
    providerLocks.set(providerId, current);
    await previous;
    try {
        return await work();
    } finally {
        release();
        if (providerLocks.get(providerId) === current) providerLocks.delete(providerId);
    }
}

function keepModelFormat(model: StoredProviderModel, type?: string): boolean {
    if (!model.apiFormat || model.apiFormatDetected) return false;
    return !!model.isManual || (type !== 'opencode-go' && !(type === 'custom' && model.apiFormat === 'openai-responses'));
}

/** A model-level setting means the row contains user-authored state. */
function hasProviderModelSettings(model: StoredProviderModel, type?: string): boolean {
    if (model.isManual || keepModelFormat(model, type)) return true;
    const values: unknown[] = [model.capabilityOverrides, model.providerOptions, model.customHeaders, model.extraBody, model.imageGenerationMode];
    return values.some(value => {
        if (value === undefined || value === null || value === '') return false;
        return typeof value === 'object' ? Object.keys(value).length > 0 : true;
    });
}

// Desktop displays the first row for an ID. Later rows can still carry settings
// the first one lacks, including individual overrides set on another row.
export function catalogById(existing: ModelCatalog, type?: string): Map<string, StoredProviderModel> {
    const byId = new Map<string, StoredProviderModel>();
    for (const row of existing) {
        if (!row || typeof row.id !== 'string' || !row.id) continue;
        const first = byId.get(row.id);
        byId.set(row.id, first ? combineStoredRows(first, row, type) : row);
    }
    return byId;
}

function combineStoredRows(first: StoredProviderModel, later: StoredProviderModel, type?: string): StoredProviderModel {
    const merged = { ...first };
    for (const key of ['capabilities', 'capabilityOverrides', 'providerOptions'] as const) {
        if (later[key]) merged[key] = { ...later[key], ...first[key] };
    }
    if (first.capabilityOverrides?.pricing && later.capabilityOverrides?.pricing) {
        merged.capabilityOverrides = {
            ...merged.capabilityOverrides,
            pricing: { ...later.capabilityOverrides.pricing, ...first.capabilityOverrides.pricing },
        };
    }
    for (const key of ['customHeaders', 'extraBody', 'imageGenerationMode'] as const) {
        if (!Object.hasOwn(first, key) && Object.hasOwn(later, key)) Object.assign(merged, { [key]: later[key] });
    }
    if (!keepModelFormat(first, type) && keepModelFormat(later, type)) {
        merged.apiFormat = later.apiFormat;
        delete merged.apiFormatDetected;
    }
    if (!first.isManual && later.isManual) {
        merged.isManual = true;
        merged.name = later.name || first.name;
    }
    return merged;
}

function preserveProviderModelSettings(model: StoredProviderModel, previous: StoredProviderModel, type?: string): StoredProviderModel {
    return {
        ...model,
        ...(previous.capabilityOverrides !== undefined ? { capabilityOverrides: previous.capabilityOverrides } : {}),
        ...(previous.providerOptions !== undefined ? { providerOptions: previous.providerOptions } : {}),
        ...(previous.customHeaders !== undefined ? { customHeaders: previous.customHeaders } : {}),
        ...(previous.extraBody !== undefined ? { extraBody: previous.extraBody } : {}),
        ...(previous.imageGenerationMode !== undefined ? { imageGenerationMode: previous.imageGenerationMode } : {}),
        ...(keepModelFormat(previous, type) ? { apiFormat: previous.apiFormat } : previous.isManual && model.apiFormat ? { apiFormatDetected: true } : {}),
        ...(previous.isManual ? { isManual: true, name: previous.name?.trim() ? previous.name : model.name } : {}),
    };
}

/**
 * Merge a complete fetched catalog without touching the provider's enabled IDs.
 * Manual rows and every per-model user setting remain authoritative. A short
 * successful response also keeps omitted rows that contain user-authored state;
 * the next complete response can refresh their catalog metadata.
 */
export function mergeProviderModelCatalog(
    existing: ModelCatalog,
    fetched: ModelCatalog,
    type?: string,
    probedAcpModelIds?: ReadonlySet<string>,
    keepFirst = false
): ModelCatalog {
    const existingById = catalogById(existing, type);
    const fetchedIds = new Set(fetched.map(model => model.id));
    const next = fetched.map(model => {
        const previous = existingById.get(model.id);
        if (!previous) return model;
        const merged = preserveProviderModelSettings(model, previous, type);
        // ACP can report effort and speed for just the current model. Only an
        // explicit probe can authoritatively clear another model's options.
        const old = previous.capabilities;
        if (type === 'acp' && old && !probedAcpModelIds?.has(model.id)) {
            let caps = merged.capabilities;
            if (old.acpEffortLevels && !caps?.acpEffortLevels) {
                caps = { ...caps, reasoning: true, reasoningLevels: old.reasoningLevels, acpEffortLevels: old.acpEffortLevels };
            }
            if (old.acpFastMode && !caps?.acpFastMode) caps = { ...caps, acpFastMode: true };
            if (old.acpUltrafast !== undefined && caps?.acpUltrafast === undefined) caps = { ...caps, acpUltrafast: old.acpUltrafast };
            merged.capabilities = caps;
        }
        return merged;
    });
    for (const model of existingById.values()) {
        if (!fetchedIds.has(model.id) && hasProviderModelSettings(model, type)) {
            // The fallback belongs to the catalog head, not to a retained manual model.
            const { acpFallbackModelId: _fallback, ...retained } = model;
            next.push(retained);
        }
    }
    // agentExecutor uses the first available ACP model only when no model is enabled.
    if (keepFirst && type === 'acp' && next.length) {
        const previous = existing[0]?.acpFallbackModelId || existing[0]?.id || 'default';
        const at = next.findIndex(model => model.id === previous);
        if (at > 0) next.unshift(...next.splice(at, 1));
        // Keep discovering models without inventing a selectable row for an absent fallback.
        if (at < 0) next[0] = { ...next[0], acpFallbackModelId: previous };
    }
    return next;
}

/**
 * Fetch and persist one provider catalog. Empty or failed fetches are explicitly
 * no-ops, because a transient provider response must never erase the old catalog.
 */
export async function syncProviderModelCatalog(input: {
    provider: SyncProvider;
    existing?: ModelCatalog;
    getState?: () => ProviderModelSyncState | undefined;
    fetchModels: (provider: SyncProvider) => Promise<ModelCatalog>;
    updateModels: (models: ModelCatalog, expected: SyncProvider) => boolean | void;
    shouldContinue?: () => boolean;
}): Promise<boolean> {
    if (input.provider.enabled === false || input.shouldContinue?.() === false) return false;
    const read = Symbol();
    const { id } = input.provider;
    try {
        const readState = input.getState ?? (() => ({ provider: input.provider, existing: input.existing ?? [] }));
        const initial = readState();
        if (!initial || initial.provider.id !== input.provider.id || initial.provider.enabled === false) return false;
        // Network latency must not serialize PUTs or explicit fetches. The DB transaction repeats this check across processes.
        backgroundReads.set(id, read);
        const fetched = await input.fetchModels(initial.provider);
        if (!fetched.length || input.shouldContinue?.() === false) return false;
        return await withProviderModelSyncLock(id, async () => {
            if (backgroundReads.get(id) !== read) return false;
            const current = readState();
            if (!current || current.provider.id !== input.provider.id || current.provider.enabled === false) return false;
            if (current.provider.revision !== initial.provider.revision || input.shouldContinue?.() === false) return false;
            const models = mergeProviderModelCatalog(current.existing, fetched, current.provider.type, undefined, current.provider.keepFirst);
            if (isDeepStrictEqual(current.existing, JSON.parse(JSON.stringify(models)))) return false;
            return input.updateModels(models, initial.provider) !== false;
        });
    } catch {
        return false;
    } finally {
        if (backgroundReads.get(id) === read) backgroundReads.delete(id);
    }
}

export type ProviderModelSyncScheduler = {
    start(): void;
    stop(): void;
    runNow(): Promise<void>;
    notifyProviderChanged(providerId: string): void;
};

type SchedulerInput = {
    listProviders: () => SyncProvider[];
    syncProvider: (providerId: string, signal: AbortSignal, responses: CatalogResponses) => Promise<void>;
    initialDelayMs?: number;
    intervalMs?: number;
    changedDelayMs?: number;
};

function scheduledProviders(input: SchedulerInput, changedId?: string) {
    try {
        return input.listProviders().filter(p => p.enabled && (changedId === undefined || p.id === changedId));
    } catch {
        console.warn('[ProviderModels] Cannot list providers; retrying on the next pass');
        return [];
    }
}

// A stalled provider gets its own deadline; neither a timeout nor a failed read cancels siblings.
async function refreshProvider(input: SchedulerInput, id: string, controller: AbortController, responses: CatalogResponses) {
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(30_000)]);
    try {
        await input.syncProvider(id, signal, responses);
    } catch {
        if (!signal.aborted) console.warn('[ProviderModels] Refresh failed; retrying on the next pass');
    }
}

export function createProviderModelSyncScheduler(input: SchedulerInput): ProviderModelSyncScheduler {
    let started = false;
    let initialTimer: ReturnType<typeof setTimeout> | undefined;
    let intervalTimer: ReturnType<typeof setInterval> | undefined;
    const changedTimers = new Map<string, ReturnType<typeof setTimeout>>();
    const running = new Map<string, AbortController>();
    const pending = new Set<string>();

    async function runProvider(id: string, changed: boolean, responses: CatalogResponses): Promise<void> {
        if (running.has(id)) {
            if (changed) pending.add(id);
            return;
        }
        const controller = new AbortController();
        running.set(id, controller);
        await refreshProvider(input, id, controller, responses);
        if (running.get(id) !== controller) return;
        running.delete(id);
        if (pending.delete(id)) schedule(id);
    }

    async function runNow(changedId?: string): Promise<void> {
        if (!started) return;
        const providers = scheduledProviders(input, changedId);
        const responses: CatalogResponses = new Map();
        await Promise.allSettled(providers.map(p => runProvider(p.id, changedId !== undefined, responses)));
    }

    // A detached timer cannot rely on a caller to handle enumeration errors.
    function schedule(id?: string) {
        void runNow(id).catch(() => console.warn('[ProviderModels] Cannot refresh providers; retrying on the next pass'));
    }

    return {
        start() {
            if (started) return;
            started = true;
            initialTimer = setTimeout(() => schedule(), input.initialDelayMs ?? PROVIDER_MODEL_SYNC_INITIAL_DELAY_MS);
            initialTimer.unref?.();
            intervalTimer = setInterval(() => schedule(), input.intervalMs ?? PROVIDER_MODEL_SYNC_INTERVAL_MS);
            intervalTimer.unref?.();
        },
        stop() {
            started = false;
            clearTimeout(initialTimer);
            clearInterval(intervalTimer);
            for (const timer of changedTimers.values()) clearTimeout(timer);
            changedTimers.clear();
            pending.clear();
            for (const controller of running.values()) controller.abort();
            running.clear();
        },
        runNow,
        notifyProviderChanged(id: string) {
            if (!started) return;
            clearTimeout(changedTimers.get(id));
            const timer = setTimeout(() => {
                changedTimers.delete(id);
                schedule(id);
            }, input.changedDelayMs ?? PROVIDER_MODEL_SYNC_CHANGED_DELAY_MS);
            changedTimers.set(id, timer);
            timer.unref?.();
        },
    };
}

export function startProviderModelSync(input: SchedulerInput, goOwnsCatalogs: boolean): void {
    stopProviderModelSync();
    if (goOwnsCatalogs) return;
    activeScheduler = createProviderModelSyncScheduler(input);
    activeScheduler.start();
}

export function stopProviderModelSync(): void {
    activeScheduler?.stop();
    activeScheduler = undefined;
}

export function providerModelSyncChanged(providerId: string): void {
    activeScheduler?.notifyProviderChanged(providerId);
}

export type { ModelCatalog, ProviderModelSyncState, SyncProvider };
