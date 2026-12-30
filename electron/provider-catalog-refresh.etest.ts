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
let embeddingItems: unknown[] = [];
const http = createServer((req, res) => {
    res.setHeader('Content-Type', 'application/json');
    res.end(JSON.stringify({ data: req.url?.endsWith('?kind=embedding') ? embeddingItems : items }));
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

it('keeps explicit clears on the first duplicate instead of restoring stale settings', async () => {
    const { id } = db.createProvider('Local', 'custom', 'test', url);
    const model = { id: 'model-router', name: 'Router' };
    const cleared = { customHeaders: null, extraBody: null, imageGenerationMode: null };
    db.updateProviderAvailableModels(id, [
        { ...model, ...cleared },
        { ...model, customHeaders: '{"old":"header"}', extraBody: '{"old":true}', imageGenerationMode: 'async' },
    ]);
    items = [model];
    await refresh(id);
    expect(stored(id)).toMatchObject([{ id: model.id, ...cleared }]);
});

it('keeps image output until the gateway declares a different output', async () => {
    const { id } = db.createProvider('Local', 'custom', 'test', url);
    const rows = [
        { id: 'unspecified', modalities: { input: ['text'] } },
        { id: 'chat', kind: 'chat' },
        { id: 'nested', modalities: { output: ['text'] } },
        { id: 'flat', output_modalities: [] },
        { id: 'draw', kind: 'image' },
    ];
    db.updateProviderAvailableModels(
        id,
        rows.map(m => ({ id: m.id, name: m.id, capabilities: { imageOutput: m.id !== 'draw' } }))
    );
    items = rows;
    await refresh(id);
    expect(stored(id).map(m => [m.id, m.capabilities?.imageOutput])).toEqual([
        ['unspecified', true],
        ['chat', false],
        ['nested', false],
        ['flat', false],
        ['draw', true],
    ]);
    items = [{ id: 'chat', name: 'Renamed' }];
    await refresh(id);
    expect(stored(id)).toMatchObject([{ id: 'chat', name: 'Renamed', capabilities: { imageOutput: false } }]);
});

it('refreshes chat but replaces stored embeddings only from a complete supplement', async () => {
    const { id } = db.createProvider('Local', 'custom', 'test', url);
    db.updateProviderAvailableModels(id, [{ id: 'old', name: 'Old', capabilities: { embedding: true } }]);
    items = [{ id: 'chat', magpie_label: 'Chat' }];
    const next = { id: 'new', kind: 'embedding' };
    for (const bad of [{ kind: 'embedding' }, null, { id: ' ', kind: 'embedding' }]) {
        embeddingItems = [next, bad];
        await refresh(id);
        expect(stored(id)).toMatchObject([{ id: 'chat' }, { id: 'old', capabilities: { embedding: true } }]);
    }
    embeddingItems = [{ id: 'drawer', kind: 'image' }, next, next];
    await refresh(id);
    expect(stored(id)).toMatchObject([{ id: 'chat' }, { id: 'new', capabilities: { embedding: true } }]);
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
