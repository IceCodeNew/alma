import { once } from 'node:events';
import { mkdtempSync, rmSync } from 'node:fs';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterAll, beforeAll, expect, it } from 'vitest';
import type { StoredProviderModel } from './database-schema';
import { syncProviderModelCatalog } from './provider-model-sync';

const dir = mkdtempSync(join(tmpdir(), 'catalog-'));
let db: import('./database-sqlite').DatabaseService;
let server: Server;
let baseUrl = '';

beforeAll(async () => {
    const { DatabaseService } = await import('./database-sqlite');
    db = Object.assign(new DatabaseService(), { dbPath: join(dir, 'test.db') });
    await db.initialize();
    server = createServer((req, res) => {
        res.setHeader('content-type', 'application/json');
        if (req.url === '/catalog') return res.end('{"data":[{"id":"m1","name":"Model One"},{"id":"m2","name":"Model Two"}]}');
        if (req.url === '/empty') return res.end('{"data":[]}');
        res.writeHead(503).end('offline');
    });
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    baseUrl = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
});

afterAll(() => {
    db?.close();
    rmSync(dir, { recursive: true, force: true });
    server?.close();
});

it('persists discoveries without selecting them or removing configured models', async () => {
    const { id } = db.createProvider('Local', 'custom', '', baseUrl);
    db.updateProviderModels(id, ['m1']);
    db.updateProviderAvailableModels(id, [{ id: 'saved', name: 'Saved', capabilityOverrides: { contextWindow: 400000 } }]);
    const controller = new AbortController();
    const refresh = (path: string) =>
        syncProviderModelCatalog({
            provider: { id },
            getState: () => {
                const row = db.getProviderByIdFromDatabaseOnly(id)!;
                return { provider: row, existing: row.availableModels };
            },
            fetchModels: async () => {
                const res = await fetch(baseUrl + path, { signal: controller.signal });
                if (!res.ok) throw new Error('catalog unavailable');
                return ((await res.json()) as { data: StoredProviderModel[] }).data;
            },
            updateModels: models => db.writeTransaction(() => !!db.updateProviderAvailableModels(id, models)),
            shouldContinue: () => !controller.signal.aborted,
        });
    expect(await refresh('/offline')).toBe(false);
    expect(await refresh('/empty')).toBe(false);
    expect(db.getProviderByIdFromDatabaseOnly(id)?.availableModels.map(m => m.id)).toEqual(['saved']);
    expect(await refresh('/catalog')).toBe(true);
    const stored = db.getProviderByIdFromDatabaseOnly(id)!;
    expect(stored.models).toEqual(['m1']);
    expect(stored.availableModels.map(m => m.id)).toEqual(['m1', 'm2', 'saved']);
    expect(stored.availableModels[2].capabilityOverrides?.contextWindow).toBe(400000);
});
