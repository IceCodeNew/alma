import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createServer, type Server } from 'node:http';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import type { StoredProviderModel } from './database-schema';
import { syncProviderModelCatalog } from './provider-model-sync';

const dir = mkdtempSync(join(tmpdir(), 'catalog-'));
let db: import('./database-sqlite').DatabaseService;
let server: Server;
let baseUrl = '';

beforeAll(async () => {
    const { DatabaseService } = await import('./database-sqlite');
    db = new DatabaseService();
    Object.assign(db, { dbPath: join(dir, 'test.db') });
    await db.initialize();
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
    db.close();
    rmSync(dir, { recursive: true, force: true });
    await new Promise<void>(resolve => server.close(() => resolve()));
});

async function list(url: string, signal: AbortSignal) {
    const response = await fetch(baseUrl + url, { signal });
    if (!response.ok) throw new Error('catalog unavailable');
    return ((await response.json()) as { data: StoredProviderModel[] }).data;
}

describe('provider model catalog persistence', () => {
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
                fetchModels: () => list(path, controller.signal),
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
});
