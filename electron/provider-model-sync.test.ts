import { once } from 'node:events';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import type { StoredProviderModel } from './database-schema';
import { fetchMagpieEmbedders } from './magpie-embedders';
import { networkFetch } from './network';
import { fetchOpenRouterModelCatalog, linkedOpenRouterModelsRequest } from './openrouter-images';
import {
    createProviderModelSyncScheduler,
    mergeProviderModelCatalog,
    providerModelSyncChanged,
    startProviderModelSync,
    stopProviderModelSync,
    syncProviderModelCatalog,
    withProviderModelSyncLock,
} from './provider-model-sync';

let server: Server;
let baseUrl = '';
const sleep = (ms: number) => new Promise(r => setTimeout(r, ms));
const deferred = () => {
    let resolve!: () => void;
    return { promise: new Promise<void>(r => (resolve = r)), resolve };
};
const fullSettings: Omit<StoredProviderModel, 'id' | 'name'> = {
    capabilityOverrides: { vision: true },
    providerOptions: { reasoning: { effort: 'high' } },
    customHeaders: '{"x-model":"one"}',
    extraBody: '{"temperature":0.2}',
    imageGenerationMode: 'async',
    apiFormat: 'anthropic',
};

beforeAll(async () => {
    server = createServer((req, res) => {
        res.setHeader('content-type', 'application/json');
        if (req.url?.endsWith('?kind=embedding')) {
            const fault = req.url.split('/')[1];
            if (fault === 'partial') res.statusCode = 206;
            const data: unknown[] = [{ id: 'new', kind: 'embedding' }, ...(fault === 'malformed' ? [{ kind: 'embedding' }] : [])];
            return res.end(JSON.stringify({ data, has_more: fault === 'more', nextPageToken: fault === 'token' ? 'next' : '' }));
        }
        if (req.url === '/tenant/v1/models') return res.end(JSON.stringify({ path: req.url, authorized: req.headers.authorization === 'Bearer fixture' }));
        if (req.url?.startsWith('/paged/')) return res.end('{"data":[{"id":"first"}],"nextPageToken":"more"}');
        if (req.url === '/catalog' || req.url === '/models') return res.end('{"data":[{"id":"m1","name":"Model One"},{"id":"m2","name":"Model Two"}]}');
        res.writeHead(503).end('offline');
    });
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    baseUrl = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
});

afterAll(() => {
    server.close();
});
afterEach(() => {
    stopProviderModelSync();
    vi.useRealTimers();
});

describe('provider model catalog sync', () => {
    it.each(['partial', 'more', 'token', 'malformed', 'complete'])('keeps old embedders unless the list is complete: %s', async fault => {
        const provider = { id: 'magpie', availableModels: [{ id: 'old', capabilities: { embedding: true } }] };
        const models = await fetchMagpieEmbedders(provider, [], `${baseUrl}/${fault}/models`, {}, async () => ({
            streaming: true,
            vision: false,
            functionCalling: false,
        }));
        expect(models.map(m => m.id)).toEqual([fault === 'complete' ? 'new' : 'old']);
    });

    it('allows a PUT while a background request is pending, discards stale revisions, and skips disabled providers', async () => {
        let fetched = false;
        let updates = 0;
        const disabled = await syncProviderModelCatalog({
            provider: { id: 'disabled', enabled: false },
            existing: [{ id: 'old', name: 'Old model' }],
            fetchModels: async () => ((fetched = true), []),
            updateModels: () => void updates++,
        });
        expect([disabled, fetched, updates]).toEqual([false, false, 0]);

        const entered = deferred();
        const release = deferred();
        let revision = 1;
        const sync = syncProviderModelCatalog({
            provider: { id: 'gw', enabled: true, revision },
            getState: () => ({ provider: { id: 'gw', enabled: true, revision }, existing: [{ id: 'old', name: 'Old' }] }),
            fetchModels: async () => {
                entered.resolve();
                await release.promise;
                return [{ id: 'stale', name: 'Stale' }];
            },
            updateModels: () => void updates++,
        });
        await entered.promise;
        const put = withProviderModelSyncLock('gw', async () => ++revision);
        await new Promise(r => setImmediate(r));
        expect(revision).toBe(2);
        release.resolve();
        await put;
        expect([await sync, updates]).toEqual([false, 0]);
    });

    it('handles linked OpenRouter endpoints, defaults, and partial/paged catalogs', async () => {
        const { url, headers } = linkedOpenRouterModelsRequest({ baseURL: `${baseUrl}/tenant/v1/`, apiKey: 'fixture' });
        expect(url).toBe(`${baseUrl}/tenant/v1/models`);
        expect(await (await networkFetch(url, { headers })).json()).toEqual({ path: '/tenant/v1/models', authorized: true });
        expect(linkedOpenRouterModelsRequest({ apiKey: 'fixture' }).url).toBe('https://openrouter.ai/api/v1/models');
        expect(() => linkedOpenRouterModelsRequest({ baseURL: 'https://', apiKey: 'fixture' })).toThrow();
        await expect(fetchOpenRouterModelCatalog(fetch, `${baseUrl}/paged`, {}, true)).rejects.toThrow('incomplete catalog');
        expect((await fetchOpenRouterModelCatalog(fetch, baseUrl, {})).models.map(m => m.id)).toEqual(['m1', 'm2']);
        await expect(fetchOpenRouterModelCatalog(fetch, baseUrl, {}, true)).rejects.toThrow('/images/models');
    });

    it('respects Go catalog ownership and runs at 20s + 10m when Node owns sync', async () => {
        vi.useFakeTimers();
        const calls: string[] = [];
        const input = { listProviders: () => [{ id: 'gw', enabled: true }], syncProvider: async (id: string) => void calls.push(id) };
        startProviderModelSync(input, true);
        providerModelSyncChanged('gw');
        await vi.advanceTimersByTimeAsync(600_000);
        expect(calls).toEqual([]);
        startProviderModelSync(input, false);
        await vi.advanceTimersByTimeAsync(19_999);
        expect(calls).toEqual([]);
        await vi.advanceTimersByTimeAsync(1);
        expect(calls).toEqual(['gw']);
        await vi.advanceTimersByTimeAsync(580_000);
        expect(calls).toEqual(['gw', 'gw']);
    });

    it('deduplicates, aborts on stop, restarts cleanly, and replays changes after list failures', async () => {
        vi.useFakeTimers();
        const calls: string[] = [];
        let writes = 0;
        const providers = [
            { id: 'enabled', enabled: true },
            { id: 'disabled', enabled: false },
        ];
        const sched = createProviderModelSyncScheduler({
            listProviders: () => providers,
            syncProvider: async (id, signal) => {
                calls.push(id);
                await sleep(50);
                if (!signal.aborted) writes++;
            },
            initialDelayMs: 10,
            intervalMs: 100,
            changedDelayMs: 1,
        });
        sched.start();
        await vi.advanceTimersByTimeAsync(10);
        sched.notifyProviderChanged('enabled');
        sched.notifyProviderChanged('enabled');
        await vi.advanceTimersByTimeAsync(1);
        expect(calls).toEqual(['enabled']);
        sched.stop();
        await vi.advanceTimersByTimeAsync(500);
        expect([calls, writes]).toEqual([['enabled'], 0]);

        let unavailable = true;
        const completed: string[] = [];
        const retry = createProviderModelSyncScheduler({
            listProviders: () => {
                if (unavailable) throw new Error('database busy');
                return [{ id: 'a', enabled: true }];
            },
            syncProvider: async id => {
                await sleep(20);
                completed.push(id);
            },
            initialDelayMs: 500,
            intervalMs: 100,
            changedDelayMs: 1,
        });
        retry.start();
        await retry.runNow();
        unavailable = false;
        await vi.advanceTimersByTimeAsync(100);
        retry.notifyProviderChanged('a');
        retry.notifyProviderChanged('a');
        await vi.advanceTimersByTimeAsync(50);
        retry.stop();
        expect(completed).toEqual(['a', 'a']);
    });

    it('aborts the in-flight request at stop and permits an immediate restart', async () => {
        const runs: AbortSignal[] = [];
        const sched = createProviderModelSyncScheduler({
            listProviders: () => [{ id: 'active', enabled: true }],
            syncProvider: async (_, signal) => {
                runs.push(signal);
                await fetch(`${baseUrl}/catalog`, { signal });
            },
        });
        sched.start();
        const first = sched.runNow();
        sched.stop();
        sched.start();
        await Promise.all([first, sched.runNow()]);
        expect(runs.map(run => run.aborted)).toEqual([true, false]);
        sched.stop();
    });
});

describe('mergeProviderModelCatalog', () => {
    it('preserves manual names/protocols, per-model settings, unprobed ACP options, gateway transitions, and omitted configured rows', () => {
        const manual = { id: 'm', name: 'Mine', apiFormat: 'anthropic' as const, isManual: true };
        expect(mergeProviderModelCatalog([manual], [{ id: 'm', name: 'Default' }], 'custom')).toEqual([manual]);

        const acpCaps = { acpEffortLevels: ['high'], reasoningLevels: ['high'], acpFastMode: true, acpUltrafast: false };
        const acpListed = [{ id: 'agent', name: 'Agent', capabilities: { streaming: true } }];
        const existingAcp = [{ id: 'agent', name: 'Agent', capabilities: acpCaps }];
        expect(mergeProviderModelCatalog(existingAcp, acpListed, 'acp')[0].capabilities).toEqual({ ...acpCaps, streaming: true, reasoning: true });
        expect(mergeProviderModelCatalog(existingAcp, acpListed, 'acp', new Set(['agent']))[0].capabilities).toEqual({ streaming: true });

        const gateway = { id: 'gw', name: 'Gateway', apiFormat: 'openai-responses' as const };
        const manualGw = { ...gateway, id: 'manual', isManual: true };
        const chat = { id: 'gw', name: 'Gateway' };
        expect(mergeProviderModelCatalog([gateway, manualGw], [chat], 'custom')).toEqual([chat, manualGw]);
        expect(mergeProviderModelCatalog([gateway, manualGw], [{ ...chat, id: 'new' }], 'custom').map(m => m.id)).toEqual(['new', 'manual']);
        expect(mergeProviderModelCatalog([chat], [gateway], 'custom')).toEqual([gateway]);

        const configured: StoredProviderModel = { id: 'configured', name: 'Configured', ...fullSettings };
        const existing = [
            { id: 'm1', name: 'Old name', ...fullSettings },
            configured,
            { id: 'gone', name: 'Gone' },
            { id: 'manual', name: 'Manual', isManual: true },
        ];
        const fetched = [
            { id: 'm1', name: 'Model One' },
            { id: 'new', name: 'New' },
        ];
        const next = mergeProviderModelCatalog(existing, fetched);
        expect(next[0]).toMatchObject({ id: 'm1', name: 'Model One', ...fullSettings });
        expect(next).toContainEqual(configured);
        expect(next.map(m => m.id)).toEqual(['m1', 'new', 'configured', 'manual']);
    });
});
