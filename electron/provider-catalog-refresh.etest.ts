import { once } from 'node:events';
import { mkdtempSync, rmSync } from 'node:fs';
import { createServer } from 'node:http';
import { homedir, tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterAll, beforeAll, expect, it } from 'vitest';
import { WebSocket, WebSocketServer } from 'ws';

const dir = mkdtempSync(join(tmpdir(), 'catalog-refresh-'));
const previousEnv = { ...process.env };
let db: typeof import('./database-sqlite').databaseService;
let api: import('./server').APIServer;
let url: string;
let items: unknown[];
const http = createServer((_, res) => {
    res.setHeader('Content-Type', 'application/json');
    res.end(JSON.stringify({ data: items }));
});

beforeAll(async () => {
    // Server imports also initialize services that use homedir() directly.
    Object.assign(process.env, { HOME: dir, USERPROFILE: dir, ALMA_DATA_DIR: dir });
    expect(homedir()).toBe(dir);
    delete process.env.ALMA_GO_PROVIDERS_WS_URL;
    db = (await import('./database-sqlite')).databaseService;
    Object.assign(db, { dbPath: join(dir, 'catalog.db') });
    await db.initialize();
    const { APIServer } = await import('./server');
    api = new APIServer(0);
    http.listen(0, '127.0.0.1');
    await once(http, 'listening');
    const address = http.address();
    if (!address || typeof address === 'string') throw new Error('No HTTP listener');
    url = `http://127.0.0.1:${address.port}`;
}, 30000);

afterAll(() => {
    http.close();
    db?.close();
    for (const key of Object.keys(process.env)) if (!(key in previousEnv)) delete process.env[key];
    Object.assign(process.env, previousEnv);
    rmSync(dir, { recursive: true, force: true });
});

const refresh = (id: string) => api['syncProviderModelsInBackground'](id, new AbortController().signal);
const stored = (id: string) => db.getProviderByIdFromDatabaseOnly(id)!.availableModels;

it('keeps settings from duplicate rows, preferring the first value even after a short list', async () => {
    const { id } = db.createProvider('Local', 'custom', 'test', url);
    const duplicates = [
        { id: 'model-router', name: 'Alias', isManual: true, capabilityOverrides: { contextWindow: 400000, vision: false }, extraBody: '{"x":1}' },
        {
            id: 'model-router',
            name: 'Other',
            capabilityOverrides: { vision: true, streaming: true },
            providerOptions: { effort: 'high' },
            extraBody: '{"x":2}',
        },
        { id: 'model-router', name: 'Bare', customHeaders: '{"a":"b"}' },
    ];
    const expected = {
        id: 'model-router',
        name: 'Alias',
        isManual: true,
        capabilityOverrides: { contextWindow: 400000, vision: false, streaming: true },
        extraBody: '{"x":1}',
        customHeaders: '{"a":"b"}',
        providerOptions: { effort: 'high' },
    };
    db.updateProviderAvailableModels(id, duplicates);
    items = [{ id: 'model-router' }];
    await refresh(id);
    expect(stored(id)).toMatchObject([expected]);
    db.updateProviderAvailableModels(id, duplicates);
    items = [{ id: 'gpt-image-1' }];
    await refresh(id);
    expect(stored(id)).toMatchObject([{ id: 'gpt-image-1' }, expected]);
    items = [{ id: 'model-router' }];
    await refresh(id);
    expect(stored(id)).toMatchObject([expected]);
});

it('rejects mixed OpenCode Go rows but accepts duplicate model aliases', async () => {
    const { id } = db.createProvider('Local', 'opencode-go', 'test', url);
    const original = [{ id: 'old', name: 'Old' }];
    db.updateProviderAvailableModels(id, original);
    for (const invalid of [null, { id: ' ' }, { modelId: 1 }]) {
        items = [{ id: 'model-router' }, invalid];
        await refresh(id);
        expect(stored(id)).toEqual(original);
    }
    items = [{ modelId: 'model-router', name: 'First' }, { model_id: 'model-router' }];
    await refresh(id);
    expect(stored(id)).toMatchObject([{ id: 'model-router', name: 'First' }]);
});

it.each(['custom', 'openai'] as const)('preserves omitted %s gateway hints over inferred defaults and honors explicit changes', async type => {
    const { id } = db.createProvider('Local', type, 'test', url);
    const model = { id: 'model-router' };
    const capabilities = { serviceTiers: ['priority'], reasoning: true, reasoningLevels: ['high'], contextWindow: 500000, maxOutputTokens: 51000 };
    db.updateProviderAvailableModels(id, [{ ...model, name: model.id, capabilities }]);
    items = [model];
    await refresh(id);
    expect(stored(id)[0].capabilities).toMatchObject(capabilities);
    items = [{ ...model, context_length: 300000, max_completion_tokens: 12000, service_tiers: [], reasoning_levels: [] }];
    await refresh(id);
    expect(stored(id)[0].capabilities).toMatchObject({ contextWindow: 300000, maxOutputTokens: 12000, serviceTiers: [], reasoningLevels: [] });
});

it('broadcasts one provider update for a committed change and none on rollback or replay', async () => {
    const { id } = db.createProvider('Local', 'custom', 'test', url);
    const sockets = new WebSocketServer({ server: http });
    const connected = once(sockets, 'connection');
    const client = new WebSocket(url);
    const [peer] = await connected;
    api['providerSyncClients'].add(peer);
    const events: unknown[] = [];
    client.on('message', data => events.push(JSON.parse(data.toString())));
    try {
        items = [{ id: 'model-router' }];
        const sql = db['sqlite']!;
        sql.exec(`CREATE TRIGGER reject_catalog BEFORE UPDATE OF available_models ON providers BEGIN SELECT RAISE(ABORT, 'blocked'); END`);
        await refresh(id);
        expect(stored(id)).toEqual([]);
        sql.exec('DROP TRIGGER reject_catalog');
        await refresh(id);
        expect(stored(id)).toMatchObject([{ id: 'model-router' }]);
        const [model] = stored(id);
        db.updateProviderAvailableModels(id, [{ capabilities: model.capabilities, id: model.id, name: model.name }]);
        const changes = sql.prepare('SELECT total_changes()').pluck();
        const before = changes.get();
        await refresh(id);
        expect(changes.get()).toBe(before);
        peer.close();
        await once(client, 'close');
        expect(events).toMatchObject([{ type: 'provider_updated', data: { id } }]);
    } finally {
        api['providerSyncClients'].delete(peer);
        client.terminate();
        sockets.close();
    }
});
