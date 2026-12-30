import { createServer, type Server } from 'node:http';
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import type { StoredProviderModel } from './database-schema';
import { createProviderModelSyncScheduler, mergeProviderModelCatalog, syncProviderModelCatalog } from './provider-model-sync';

let server: Server;
let baseUrl = '';

beforeAll(async () => {
    server = createServer((req, res) => {
        if (req.url === '/catalog') {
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
    vi.useRealTimers();
});

describe('provider model catalog sync', () => {
    it('adds fetched models without changing enabled IDs or per-model settings', async () => {
        const enabledModels = ['m1'];
        const existing: StoredProviderModel[] = [
            {
                id: 'm1',
                name: 'Old name',
                capabilityOverrides: { vision: true },
                providerOptions: { reasoning: { effort: 'high' } },
                customHeaders: '{"x-model":"one"}',
                extraBody: '{"temperature":0.2}',
                imageGenerationMode: 'async' as const,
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
        expect(enabledModels).toEqual(['m1']);
        expect(stored.map(model => model.id)).toEqual(['m1', 'm2', 'manual']);
        expect(stored[0]).toMatchObject({
            id: 'm1',
            name: 'Model One',
            capabilityOverrides: { vision: true },
            providerOptions: { reasoning: { effort: 'high' } },
            customHeaders: '{"x-model":"one"}',
            extraBody: '{"temperature":0.2}',
            imageGenerationMode: 'async',
        });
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
        const scheduler = createProviderModelSyncScheduler({
            listProviders: () => [
                { id: 'enabled', enabled: true },
                { id: 'disabled', enabled: false },
            ],
            syncProvider: async providerId => {
                calls.push(providerId);
                await new Promise(resolve => setTimeout(resolve, 50));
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
    });
});

describe('mergeProviderModelCatalog', () => {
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
