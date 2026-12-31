import { isDeepStrictEqual } from 'node:util';
import type { CatalogResponses } from './catalog-http';
import type { StoredProviderModel } from './database-schema';

const SETTING_KEYS = ['capabilityOverrides', 'providerOptions', 'customHeaders', 'extraBody', 'imageGenerationMode'] as const;

type SyncProvider = { id: string; keepFirst?: boolean; type?: string; enabled?: boolean | null; revision?: string | number | null };
type SchedulerInput = {
    listProviders: () => SyncProvider[];
    syncProvider: (providerId: string, signal: AbortSignal, responses: CatalogResponses) => Promise<void>;
    initialDelayMs?: number;
    intervalMs?: number;
    changedDelayMs?: number;
};
export type ProviderModelSyncScheduler = { start(): void; stop(): void; runNow(): Promise<void>; notifyProviderChanged(providerId: string): void };

const providerLocks = new Map<string, Promise<void>>();
const backgroundReads = new Map<string, symbol>();
let activeScheduler: ProviderModelSyncScheduler | undefined;

export const manualCatalogFetched = (providerId: string): void => void backgroundReads.delete(providerId);

export async function withProviderModelSyncLock<T>(providerId: string, work: () => Promise<T>): Promise<T> {
    const previous = providerLocks.get(providerId) ?? Promise.resolve();
    let release!: () => void;
    const current = new Promise<void>(resolve => (release = resolve));
    providerLocks.set(providerId, current);
    await previous;
    try {
        return await work();
    } finally {
        release();
        if (providerLocks.get(providerId) === current) providerLocks.delete(providerId);
    }
}

const keepModelFormat = (model: StoredProviderModel, type?: string): boolean =>
    !!model.apiFormat &&
    !model.apiFormatDetected &&
    (!!model.isManual || (type !== 'opencode-go' && !(type === 'custom' && model.apiFormat === 'openai-responses')));

const hasProviderModelSettings = (model: StoredProviderModel, type?: string): boolean =>
    !!model.isManual ||
    keepModelFormat(model, type) ||
    SETTING_KEYS.some(k => {
        const v = model[k];
        return v !== undefined && v !== null && v !== '' && (typeof v !== 'object' || Object.keys(v).length > 0);
    });

// First row wins on display while later duplicates contribute missing settings.
export function catalogById(existing: StoredProviderModel[], type?: string): Map<string, StoredProviderModel> {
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
        merged.capabilityOverrides = { ...merged.capabilityOverrides, pricing: { ...later.capabilityOverrides.pricing, ...first.capabilityOverrides.pricing } };
    }
    for (const key of SETTING_KEYS.slice(2)) {
        if (!Object.hasOwn(first, key) && Object.hasOwn(later, key)) Object.assign(merged, { [key]: later[key] });
    }
    if (!keepModelFormat(first, type) && keepModelFormat(later, type)) {
        merged.apiFormat = later.apiFormat;
        delete merged.apiFormatDetected;
    }
    if (!first.isManual && later.isManual) Object.assign(merged, { isManual: true, name: later.name || first.name });
    return merged;
}

function preserveProviderModelSettings(model: StoredProviderModel, previous: StoredProviderModel, type?: string): StoredProviderModel {
    const merged: StoredProviderModel = { ...model };
    for (const key of SETTING_KEYS) {
        if (previous[key] !== undefined) Object.assign(merged, { [key]: previous[key] });
    }
    if (keepModelFormat(previous, type)) merged.apiFormat = previous.apiFormat;
    else if (previous.isManual && model.apiFormat) merged.apiFormatDetected = true;
    if (previous.isManual) Object.assign(merged, { isManual: true, name: previous.name?.trim() ? previous.name : model.name });
    return merged;
}

export function mergeProviderModelCatalog(
    existing: StoredProviderModel[],
    fetched: StoredProviderModel[],
    type?: string,
    probedAcpModelIds?: ReadonlySet<string>,
    keepFirst = false
): StoredProviderModel[] {
    const existingById = catalogById(existing, type);
    const fetchedIds = new Set(fetched.map(m => m.id));
    const next = fetched.map(model => {
        const previous = existingById.get(model.id);
        if (!previous) return model;
        const merged = preserveProviderModelSettings(model, previous, type);
        // Only an explicit probe can clear ACP effort/speed options reported on another turn.
        const old = previous.capabilities;
        if (type === 'acp' && old && !probedAcpModelIds?.has(model.id)) {
            let caps = merged.capabilities;
            if (old.acpEffortLevels && !caps?.acpEffortLevels)
                caps = { ...caps, reasoning: true, reasoningLevels: old.reasoningLevels, acpEffortLevels: old.acpEffortLevels };
            if (old.acpFastMode && !caps?.acpFastMode) caps = { ...caps, acpFastMode: true };
            if (old.acpUltrafast !== undefined && caps?.acpUltrafast === undefined) caps = { ...caps, acpUltrafast: old.acpUltrafast };
            merged.capabilities = caps;
        }
        return merged;
    });
    for (const model of existingById.values()) {
        if (!fetchedIds.has(model.id) && hasProviderModelSettings(model, type)) {
            const { acpFallbackModelId: _, ...retained } = model;
            next.push(retained);
        }
    }
    // Preserve the coder's fallback when no ACP model is enabled without inventing a selectable row.
    if (keepFirst && type === 'acp' && next.length) {
        const previous = existing[0]?.acpFallbackModelId || existing[0]?.id || 'default';
        const at = next.findIndex(m => m.id === previous);
        if (at > 0) next.unshift(...next.splice(at, 1));
        if (at < 0) next[0] = { ...next[0], acpFallbackModelId: previous };
    }
    return next;
}

export async function syncProviderModelCatalog(input: {
    provider: SyncProvider;
    existing?: StoredProviderModel[];
    getState?: () => { provider: SyncProvider; existing: StoredProviderModel[] } | undefined;
    fetchModels: (provider: SyncProvider) => Promise<StoredProviderModel[]>;
    updateModels: (models: StoredProviderModel[], expected: SyncProvider) => boolean | void;
    shouldContinue?: () => boolean;
}): Promise<boolean> {
    if (input.provider.enabled === false || input.shouldContinue?.() === false) return false;
    const read = Symbol();
    const { id } = input.provider;
    try {
        const readState = () => {
            const state = input.getState ? input.getState() : { provider: input.provider, existing: input.existing ?? [] };
            return state && state.provider.id === id && state.provider.enabled !== false ? state : undefined;
        };
        const initial = readState();
        if (!initial) return false;
        backgroundReads.set(id, read);
        const fetched = await input.fetchModels(initial.provider);
        if (!fetched.length || input.shouldContinue?.() === false) return false;
        return await withProviderModelSyncLock(id, async () => {
            if (backgroundReads.get(id) !== read) return false;
            const current = readState();
            if (!current || current.provider.revision !== initial.provider.revision || input.shouldContinue?.() === false) return false;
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

function listScheduledProviders(input: SchedulerInput, changedId?: string) {
    try {
        return input.listProviders().filter(p => p.enabled && (changedId === undefined || p.id === changedId));
    } catch {
        console.warn('[ProviderModels] Cannot list providers; retrying on the next pass');
        return [];
    }
}

async function runRefresh(input: SchedulerInput, id: string, controller: AbortController, responses: CatalogResponses) {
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
        await runRefresh(input, id, controller, responses);
        if (running.get(id) !== controller) return;
        running.delete(id);
        if (pending.delete(id)) schedule(id);
    }

    async function runNow(changedId?: string): Promise<void> {
        if (!started) return;
        const responses: CatalogResponses = new Map();
        await Promise.allSettled(listScheduledProviders(input, changedId).map(p => runProvider(p.id, changedId !== undefined, responses)));
    }

    const schedule = (id?: string) => void runNow(id).catch(() => console.warn('[ProviderModels] Cannot refresh providers; retrying on the next pass'));

    return {
        start() {
            if (started) return;
            started = true;
            initialTimer = setTimeout(() => schedule(), input.initialDelayMs ?? 20_000);
            initialTimer.unref?.();
            intervalTimer = setInterval(() => schedule(), input.intervalMs ?? 10 * 60 * 1000);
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
            }, input.changedDelayMs ?? 1_000);
            changedTimers.set(id, timer);
            timer.unref?.();
        },
    };
}

export function startProviderModelSync(input: SchedulerInput, goOwnsCatalogs: boolean): void {
    stopProviderModelSync();
    if (!goOwnsCatalogs) (activeScheduler = createProviderModelSyncScheduler(input)).start();
}

export function stopProviderModelSync(): void {
    activeScheduler?.stop();
    activeScheduler = undefined;
}

export const providerModelSyncChanged = (providerId: string): void => activeScheduler?.notifyProviderChanged(providerId);
