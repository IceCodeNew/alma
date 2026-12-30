import type { StoredProviderModel } from './database-schema';

/** Delay after server startup before the first provider catalog refresh. */
export const PROVIDER_MODEL_SYNC_INITIAL_DELAY_MS = 20_000;
/** Period between complete provider catalog refreshes. */
export const PROVIDER_MODEL_SYNC_INTERVAL_MS = 10 * 60 * 1000;
/** Delay before an enabled provider changed notification is coalesced. */
export const PROVIDER_MODEL_SYNC_CHANGED_DELAY_MS = 1_000;

type SyncProvider = { id: string; enabled?: boolean | null };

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

/**
 * Merge a complete fetched catalog without touching the provider's enabled IDs.
 * Manual rows and every per-model user setting remain authoritative.
 */
export function mergeProviderModelCatalog(existing: ModelCatalog, fetched: ModelCatalog): ModelCatalog {
    const existingById = new Map(existing.filter(model => model && typeof model.id === 'string').map(model => [model.id, model]));
    const fetchedIds = new Set(fetched.map(model => model.id));
    const next = fetched.map(model => {
        const previous = existingById.get(model.id);
        return previous
            ? {
                  ...model,
                  capabilityOverrides: previous.capabilityOverrides,
                  providerOptions: previous.providerOptions,
                  customHeaders: previous.customHeaders,
                  extraBody: previous.extraBody,
                  imageGenerationMode: previous.imageGenerationMode,
                  ...(previous.isManual ? { isManual: true } : {}),
              }
            : model;
    });
    for (const model of existing) {
        if (model.isManual && !fetchedIds.has(model.id)) next.push(model);
    }
    return next;
}

/**
 * Fetch and persist one provider catalog. Empty or failed fetches are explicitly
 * no-ops, because a transient provider response must never erase the old catalog.
 */
export async function syncProviderModelCatalog(input: {
    provider: SyncProvider;
    existing: ModelCatalog;
    fetchModels: () => Promise<ModelCatalog>;
    updateModels: (models: ModelCatalog) => void | Promise<void>;
}): Promise<boolean> {
    if (input.provider.enabled === false) return false;
    return withProviderModelSyncLock(input.provider.id, async () => {
        try {
            const fetched = await input.fetchModels();
            if (fetched.length === 0) return false;
            await input.updateModels(mergeProviderModelCatalog(input.existing, fetched));
            return true;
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

export function createProviderModelSyncScheduler(input: {
    listProviders: () => SyncProvider[];
    syncProvider: (providerId: string) => Promise<void>;
    initialDelayMs?: number;
    intervalMs?: number;
    changedDelayMs?: number;
}): ProviderModelSyncScheduler {
    let started = false;
    let initialTimer: ReturnType<typeof setTimeout> | undefined;
    let intervalTimer: ReturnType<typeof setInterval> | undefined;
    const changedTimers = new Map<string, ReturnType<typeof setTimeout>>();
    const inFlight = new Set<string>();

    const runProvider = async (providerId: string): Promise<void> => {
        if (inFlight.has(providerId)) return;
        inFlight.add(providerId);
        try {
            await input.syncProvider(providerId);
        } catch (error) {
            console.error(`[ProviderModels] ${providerId} sync failed:`, error);
        } finally {
            inFlight.delete(providerId);
        }
    };

    const runNow = async (): Promise<void> => {
        const providers = input.listProviders().filter(provider => provider.enabled !== false);
        await Promise.all(providers.map(provider => runProvider(provider.id)));
    };

    const scheduler: ProviderModelSyncScheduler = {
        start() {
            if (started) return;
            started = true;
            initialTimer = setTimeout(() => {
                void runNow();
            }, input.initialDelayMs ?? PROVIDER_MODEL_SYNC_INITIAL_DELAY_MS);
            initialTimer.unref?.();
            intervalTimer = setInterval(() => {
                void runNow();
            }, input.intervalMs ?? PROVIDER_MODEL_SYNC_INTERVAL_MS);
            intervalTimer.unref?.();
        },
        stop() {
            started = false;
            if (initialTimer) clearTimeout(initialTimer);
            if (intervalTimer) clearInterval(intervalTimer);
            for (const timer of changedTimers.values()) clearTimeout(timer);
            changedTimers.clear();
            initialTimer = undefined;
            intervalTimer = undefined;
        },
        runNow,
        notifyProviderChanged(providerId: string) {
            if (!started) return;
            const previous = changedTimers.get(providerId);
            if (previous) clearTimeout(previous);
            const timer = setTimeout(() => {
                changedTimers.delete(providerId);
                const provider = input.listProviders().find(candidate => candidate.id === providerId);
                if (provider && provider.enabled !== false) void runProvider(providerId);
            }, input.changedDelayMs ?? PROVIDER_MODEL_SYNC_CHANGED_DELAY_MS);
            changedTimers.set(providerId, timer);
            timer.unref?.();
        },
    };
    return scheduler;
}

export function startProviderModelSync(input: Parameters<typeof createProviderModelSyncScheduler>[0]): ProviderModelSyncScheduler {
    activeScheduler?.stop();
    activeScheduler = createProviderModelSyncScheduler(input);
    activeScheduler.start();
    return activeScheduler;
}

export function stopProviderModelSync(): void {
    activeScheduler?.stop();
    activeScheduler = undefined;
}

export function providerModelSyncChanged(providerId: string): void {
    activeScheduler?.notifyProviderChanged(providerId);
}

export function resetProviderModelSyncForTests(): void {
    stopProviderModelSync();
    providerLocks.clear();
}

export type { ModelCatalog, SyncProvider };
