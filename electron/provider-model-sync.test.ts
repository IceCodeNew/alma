import { createServer, type Server } from 'node:http';
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { fetchOpenRouterModelCatalog, linkedOpenRouterModelsRequest } from './openrouter-images';
import { networkFetch } from './network';
import type { StoredProviderModel } from './database-schema';
import {
    createProviderModelSyncScheduler,
    mergeProviderModelCatalog,
    providerModelSyncChanged,
    startProviderModelSync,
    stopProviderModelSync,
    syncProviderModelCatalog,
    withProviderModelSyncLock,
} from './provider-model-sync';
import { fetchMagpieEmbedders } from './magpie-embedders';

let server: Server;
let baseUrl = '';

beforeAll(async () => {
    server = createServer((req, res) => {
        if (req.url?.endsWith('?kind=embedding')) {
            const fault = req.url.split('/')[1];
            const data: unknown[] = [{ id: 'new', kind: 'embedding' }];
            if (fault === 'malformed') data.push({ kind: 'embedding' });
            if (fault === 'partial') res.statusCode = 206;
            res.end(JSON.stringify({ data, has_more: fault === 'more', nextPageToken: fault === 'token' ? 'next' : '' }));
            return;
        }
        if (req.url === '/tenant/v1/models') {
            res.setHeader('content-type', 'application/json');
            res.end(JSON.stringify({ path: req.url, authorized: req.headers.authorization === 'Bearer fixture' }));
            return;
        }
        if (req.url === '/paged/models' || req.url === '/paged/images/models') {
            res.setHeader('content-type', 'application/json');
            res.end(JSON.stringify({ data: [{ id: 'first' }], nextPageToken: 'more' }));
            return;
        }
        if (req.url === '/catalog' || req.url === '/models') {
            res.setHeader('content-type', 'application/json');
            res.end(
                JSON.stringify({
                    data: [
                        { id: 'm1', name: 'Model One' },
                        { id: 'm2', name: 'Model Two' },
                    ],
                })
            );
            return;
        }
        if (req.url === '/empty') {
            res.setHeader('content-type', 'application/json');
            res.end(JSON.stringify({ data: [] }));
            return;
        }
        res.statusCode = 503;
        res.end('offline');
    });
    await new Promise<void>(resolve => server.listen(0, '127.0.0.1', resolve));
    const address = server.address();
    if (!address || typeof address === 'string') throw new Error('fixture did not bind');
    baseUrl = `http://127.0.0.1:${address.port}`;
});

afterAll(async () => {
    await new Promise<void>(resolve => server.close(() => resolve()));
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

    it('keeps manual names and protocols when the provider starts listing the same ID', () => {
        const manual = { id: 'm', name: 'Mine', apiFormat: 'anthropic' as const, isManual: true };
        expect(mergeProviderModelCatalog([manual], [{ id: 'm', name: 'Default' }], 'custom')).toEqual([manual]);
    });

    it('allows a PUT while a background request is pending', async () => {
        let start!: () => void;
        let finish!: () => void;
        const entered = new Promise<void>(resolve => {
            start = resolve;
        });
        const release = new Promise<void>(resolve => {
            finish = resolve;
        });
        let revision = 1;
        const sync = syncProviderModelCatalog({
            provider: { id: 'gw' },
            getState: () => ({ provider: { id: 'gw', revision }, existing: [] }),
            fetchModels: async () => {
                start();
                await release;
                return [{ id: 'stale', name: 'Stale' }];
            },
            updateModels: () => true,
        });
        await entered;
        const put = withProviderModelSyncLock('gw', async () => ++revision);
        await new Promise(resolve => setImmediate(resolve));
        const beforeResponse = revision;
        finish();
        await put;
        expect(beforeResponse).toBe(2);
        expect(await sync).toBe(false);
    });

    it('sends the linked OpenRouter credential to the configured ACP catalog endpoint', async () => {
        const { url, headers } = linkedOpenRouterModelsRequest({ baseURL: `${baseUrl}/tenant/v1/`, apiKey: 'fixture' });
        expect(url).toBe(`${baseUrl}/tenant/v1/models`);
        const response = await networkFetch(url, { headers });
        expect(await response.json()).toEqual({ path: '/tenant/v1/models', authorized: true });
    });

    it('uses the official endpoint only for an unconfigured OpenRouter base', () => {
        expect(linkedOpenRouterModelsRequest({ apiKey: 'fixture' }).url).toBe('https://openrouter.ai/api/v1/models');
        expect(() => linkedOpenRouterModelsRequest({ baseURL: 'https://', apiKey: 'fixture' })).toThrow();
    });

    it('rejects a nonempty OpenRouter page with a continuation token during sync', async () => {
        await expect(fetchOpenRouterModelCatalog(fetch, `${baseUrl}/paged`, {}, true)).rejects.toThrow('incomplete catalog');
    });

    it('does not start a second clock or react to changes when Go owns catalog sync', async () => {
        vi.useFakeTimers();
        const calls: string[] = [];
        const input = {
            listProviders: () => [{ id: 'gw', enabled: true }],
            syncProvider: async (id: string) => {
                calls.push(id);
            },
        };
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

    it('adds fetched models without changing per-model settings', async () => {
        const existing: StoredProviderModel[] = [
            {
                id: 'm1',
                name: 'Old name',
                capabilityOverrides: { vision: true },
                providerOptions: { reasoning: { effort: 'high' } },
                customHeaders: '{"x-model":"one"}',
                extraBody: '{"temperature":0.2}',
                imageGenerationMode: 'async' as const,
                apiFormat: 'anthropic',
            },
            { id: 'manual', name: 'Hand added', isManual: true },
        ];
        let stored = existing;
        const response = await fetch(`${baseUrl}/catalog`);
        const fetched = ((await response.json()) as { data: { id: string; name: string }[] }).data;
        const updated = await syncProviderModelCatalog({
            provider: { id: 'provider', enabled: true },
            existing,
            fetchModels: async () => fetched,
            updateModels: next => {
                stored = next;
            },
        });

        expect(updated).toBe(true);
        expect(stored.map(model => model.id)).toEqual(['m1', 'm2', 'manual']);
        expect(stored[0]).toMatchObject({
            id: 'm1',
            name: 'Model One',
            capabilityOverrides: { vision: true },
            providerOptions: { reasoning: { effort: 'high' } },
            customHeaders: '{"x-model":"one"}',
            extraBody: '{"temperature":0.2}',
            imageGenerationMode: 'async',
            apiFormat: 'anthropic',
        });
    });

    it('allows a partial OpenRouter preview but rejects that same result for background sync', async () => {
        const manual = await fetchOpenRouterModelCatalog(fetch, baseUrl, {});
        expect(manual.models.map(model => model.id)).toEqual(['m1', 'm2']);
        await expect(fetchOpenRouterModelCatalog(fetch, baseUrl, {}, true)).rejects.toThrow('/images/models');
    });

    it('keeps the old catalog on a failed or empty response', async () => {
        const existing = [{ id: 'old', name: 'Old model' }];
        let updates = 0;
        const failed = await syncProviderModelCatalog({
            provider: { id: 'provider', enabled: true },
            existing,
            fetchModels: async () => {
                const response = await fetch(`${baseUrl}/offline`);
                if (!response.ok) throw new Error('catalog unavailable');
                return [];
            },
            updateModels: () => {
                updates++;
            },
        });
        const empty = await syncProviderModelCatalog({
            provider: { id: 'provider', enabled: true },
            existing,
            fetchModels: async () => {
                const response = await fetch(`${baseUrl}/empty`);
                return ((await response.json()) as { data: never[] }).data;
            },
            updateModels: () => {
                updates++;
            },
        });

        expect(failed).toBe(false);
        expect(empty).toBe(false);
        expect(updates).toBe(0);
    });

    it('does not fetch a disabled provider', async () => {
        let fetched = false;
        const updated = await syncProviderModelCatalog({
            provider: { id: 'disabled', enabled: false },
            existing: [{ id: 'old', name: 'Old model' }],
            fetchModels: async () => {
                fetched = true;
                return [{ id: 'new', name: 'New model' }];
            },
            updateModels: () => {
                throw new Error('disabled provider should not update');
            },
        });

        expect(updated).toBe(false);
        expect(fetched).toBe(false);
    });

    it('deduplicates a provider while keeping the timer lifecycle controllable', async () => {
        vi.useFakeTimers();
        const calls: string[] = [];
        let writes = 0;
        const scheduler = createProviderModelSyncScheduler({
            listProviders: () => [
                { id: 'enabled', enabled: true },
                { id: 'disabled', enabled: false },
            ],
            syncProvider: async (providerId, signal) => {
                calls.push(providerId);
                await new Promise(resolve => setTimeout(resolve, 50));
                if (!signal.aborted) writes++;
            },
            initialDelayMs: 10,
            intervalMs: 100,
            changedDelayMs: 1,
        });

        scheduler.start();
        await vi.advanceTimersByTimeAsync(10);
        scheduler.notifyProviderChanged('enabled');
        scheduler.notifyProviderChanged('enabled');
        await vi.advanceTimersByTimeAsync(1);
        expect(calls).toEqual(['enabled']);

        scheduler.stop();
        await vi.advanceTimersByTimeAsync(500);
        expect(calls).toEqual(['enabled']);
        expect(writes).toBe(0);
    });

    it('aborts the in-flight request at stop and permits an immediate restart', async () => {
        const runs: AbortSignal[] = [];
        const scheduler = createProviderModelSyncScheduler({
            listProviders: () => [{ id: 'active', enabled: true }],
            syncProvider: async (_, signal) => {
                runs.push(signal);
                await fetch(baseUrl + '/catalog', { signal });
            },
        });
        scheduler.start();
        const first = scheduler.runNow();
        scheduler.stop();
        scheduler.start();
        await Promise.all([first, scheduler.runNow()]);
        expect(runs.map(run => run.aborted)).toEqual([true, false]);
        scheduler.stop();
    });

    it('retries after a list failure and replays changes received during a refresh', async () => {
        vi.useFakeTimers();
        let unavailable = true;
        const completed: string[] = [];
        const scheduler = createProviderModelSyncScheduler({
            listProviders: () => {
                if (unavailable) throw new Error('database busy');
                return [{ id: 'a', enabled: true }];
            },
            syncProvider: async id => {
                await new Promise(resolve => setTimeout(resolve, 20));
                completed.push(id);
            },
            initialDelayMs: 500,
            intervalMs: 100,
            changedDelayMs: 1,
        });
        scheduler.start();
        try {
            await scheduler.runNow();
            unavailable = false;
            await vi.advanceTimersByTimeAsync(100);
            scheduler.notifyProviderChanged('a');
            scheduler.notifyProviderChanged('a');
            await vi.advanceTimersByTimeAsync(50);
            expect(completed).toEqual(['a', 'a']);
        } finally {
            scheduler.stop();
        }
    });

    it('retains the local name when a manual model appears in a provider list', () => {
        const manual = { id: 'm', name: 'Alias', isManual: true };
        expect(mergeProviderModelCatalog([manual], [{ id: 'm', name: 'Remote' }])).toEqual([manual]);
    });

    it('discards a result when provider configuration changes during fetch', async () => {
        let state = {
            provider: { id: 'provider', enabled: true, revision: 1 },
            existing: [{ id: 'old', name: 'Old model' }],
        };
        let releaseFetch!: () => void;
        const fetchStarted = new Promise<void>(resolve => {
            releaseFetch = resolve;
        });
        let markFetchEntered!: () => void;
        const fetchEntered = new Promise<void>(resolve => {
            markFetchEntered = resolve;
        });
        let updates = 0;

        const sync = syncProviderModelCatalog({
            provider: state.provider,
            getState: () => state,
            fetchModels: async () => {
                markFetchEntered();
                await fetchStarted;
                return [{ id: 'new', name: 'New model' }];
            },
            updateModels: () => {
                updates++;
            },
        });
        await fetchEntered;
        state = { ...state, provider: { ...state.provider, revision: 2 } };
        releaseFetch();

        expect(await sync).toBe(false);
        expect(updates).toBe(0);
    });
});

describe('mergeProviderModelCatalog', () => {
    it('keeps unprobed ACP effort and speed options but respects an explicit probe', () => {
        const capabilities = { acpEffortLevels: ['high'], reasoningLevels: ['high'], acpFastMode: true, acpUltrafast: false };
        const existing = [{ id: 'agent', name: 'Agent', capabilities }];
        const listed = [{ id: 'agent', name: 'Agent', capabilities: { streaming: true } }];
        expect(mergeProviderModelCatalog(existing, listed, 'acp')[0].capabilities).toEqual({ ...capabilities, streaming: true, reasoning: true });
        expect(mergeProviderModelCatalog(existing, listed, 'acp', new Set(['agent']))[0].capabilities).toEqual({ streaming: true });
    });

    it('tracks gateway protocol changes without pinning a detected Responses model', () => {
        const gateway = { id: 'gw', name: 'Gateway', apiFormat: 'openai-responses' as const };
        const manual = { ...gateway, id: 'manual', isManual: true };
        const chat = { id: 'gw', name: 'Gateway' };
        expect(mergeProviderModelCatalog([gateway, manual], [chat], 'custom')).toEqual([chat, manual]);
        expect(mergeProviderModelCatalog([gateway, manual], [{ ...chat, id: 'new' }], 'custom').map(m => m.id)).toEqual(['new', 'manual']);
        expect(mergeProviderModelCatalog([chat], [gateway], 'custom')).toEqual([gateway]);
    });

    it('retains an omitted model with user configuration after a short successful catalog', () => {
        const configured: StoredProviderModel = {
            id: 'configured',
            name: 'Configured model',
            capabilityOverrides: { vision: true },
            providerOptions: { reasoning: { effort: 'high' } },
            customHeaders: '{"x-model":"configured"}',
            extraBody: '{"temperature":0.2}',
            imageGenerationMode: 'async',
            apiFormat: 'anthropic',
        };

        const next = mergeProviderModelCatalog([configured], [{ id: 'new', name: 'New' }]);

        expect(next).toContainEqual(configured);
        expect(next.map(model => model.id)).toEqual(['new', 'configured']);
    });

    it('does not retain a non-manual model omitted from a successful catalog', () => {
        const next = mergeProviderModelCatalog(
            [
                { id: 'gone', name: 'Gone' },
                { id: 'manual', name: 'Manual', isManual: true },
            ],
            [{ id: 'new', name: 'New' }]
        );
        expect(next.map(model => model.id)).toEqual(['new', 'manual']);
    });
});
