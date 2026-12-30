import { isDeepStrictEqual } from 'node:util';
import type { StoredProviderModel } from './database-schema';

/** Delay after server startup before the first provider catalog refresh. */
export const PROVIDER_MODEL_SYNC_INITIAL_DELAY_MS = 20_000;
/** Period between complete provider catalog refreshes. */
export const PROVIDER_MODEL_SYNC_INTERVAL_MS = 10 * 60 * 1000;
/** Delay before an enabled provider changed notification is coalesced. */
export const PROVIDER_MODEL_SYNC_CHANGED_DELAY_MS = 1_000;

type SyncProvider = { id: string; type?: string; enabled?: boolean | null; revision?: string | number | null };

type ProviderModelSyncState = {
    provider: SyncProvider;
    existing: ModelCatalog;
};

type ModelCatalog = StoredProviderModel[];

const providerLocks = new Map<string, Promise<void>>();
let activeScheduler: ProviderModelSyncScheduler | undefined;

/** Serialize manual and background work for one provider without blocking others. */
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
    if (!model.apiFormat) return false;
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
    for (const key of ['customHeaders', 'extraBody', 'imageGenerationMode'] as const) {
        if (!Object.hasOwn(first, key) && Object.hasOwn(later, key)) Object.assign(merged, { [key]: later[key] });
    }
    if (!keepModelFormat(first, type) && keepModelFormat(later, type)) merged.apiFormat = later.apiFormat;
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
        ...(keepModelFormat(previous, type) ? { apiFormat: previous.apiFormat } : {}),
        ...(previous.isManual ? { isManual: true, name: previous.name || model.name } : {}),
    };
}

/**
 * Merge a complete fetched catalog without touching the provider's enabled IDs.
 * Manual rows and every per-model user setting remain authoritative. A short
 * successful response also keeps omitted rows that contain user-authored state;
 * the next complete response can refresh their catalog metadata.
 */
export function mergeProviderModelCatalog(existing: ModelCatalog, fetched: ModelCatalog, type?: string, probedAcpModelIds?: ReadonlySet<string>): ModelCatalog {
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
        if (!fetchedIds.has(model.id) && hasProviderModelSettings(model, type)) next.push(model);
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
    return withProviderModelSyncLock(input.provider.id, async () => {
        try {
            if (input.shouldContinue?.() === false) return false;
            const readState = input.getState ?? (() => ({ provider: input.provider, existing: input.existing ?? [] }));
            const initial = readState();
            if (!initial || initial.provider.id !== input.provider.id || initial.provider.enabled === false) return false;

            const fetched = await input.fetchModels(initial.provider);
            if (fetched.length === 0 || input.shouldContinue?.() === false) return false;

            // Re-read under the per-provider lock. This prevents a snapshot taken
            // before a PUT from overwriting newer model settings or enabled IDs.
            const current = readState();
            if (!current || current.provider.id !== input.provider.id || current.provider.enabled === false) return false;
            if (current.provider.revision !== initial.provider.revision) return false;
            if (input.shouldContinue?.() === false) return false;

            const next = mergeProviderModelCatalog(current.existing, fetched, current.provider.type);
            // Compare the persisted JSON, not key order or transient undefined fields.
            if (isDeepStrictEqual(current.existing, JSON.parse(JSON.stringify(next)))) return false;
            return input.updateModels(next, initial.provider) !== false;
        } catch {
            return false;
        }
    });
}

export type ProviderModelSyncScheduler = {
    start(): void;
    stop(): void;
    runNow(): Promise<void>;
    notifyProviderChanged(providerId: string): void;
};

type SchedulerInput = {
    listProviders: () => SyncProvider[];
    syncProvider: (providerId: string, signal: AbortSignal) => Promise<void>;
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

async function refreshProvider(input: SchedulerInput, id: string, controller: AbortController) {
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(30_000)]);
    try {
        await input.syncProvider(id, signal);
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

    async function runProvider(id: string, changed: boolean): Promise<void> {
        if (running.has(id)) {
            if (changed) pending.add(id);
            return;
        }
        const controller = new AbortController();
        running.set(id, controller);
        await refreshProvider(input, id, controller);
        if (running.get(id) !== controller) return;
        running.delete(id);
        if (pending.delete(id)) void runNow(id);
    }

    async function runNow(changedId?: string): Promise<void> {
        if (!started) return;
        const providers = scheduledProviders(input, changedId);
        await Promise.all(providers.map(p => runProvider(p.id, changedId !== undefined)));
    }

    return {
        start() {
            if (started) return;
            started = true;
            initialTimer = setTimeout(() => void runNow(), input.initialDelayMs ?? PROVIDER_MODEL_SYNC_INITIAL_DELAY_MS);
            initialTimer.unref?.();
            intervalTimer = setInterval(() => void runNow(), input.intervalMs ?? PROVIDER_MODEL_SYNC_INTERVAL_MS);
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
                void runNow(id);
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
