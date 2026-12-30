import { once } from 'node:events';
import { mkdtempSync, rmSync } from 'node:fs';
import { createServer } from 'node:http';
import { homedir, tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterAll, beforeAll, expect, it } from 'vitest';
import { WebSocket, WebSocketServer } from 'ws';

const dir = mkdtempSync(join(tmpdir(), 'catalog-refresh-'));
const previousEnv = { ...process.env };
const bridgeSecret = crypto.randomUUID();
let db: typeof import('./database-sqlite').databaseService;
let api: import('./server').APIServer;
let url: string;
let items: unknown[];
let embeddingItems: unknown[] = [];
let onRequest: import('node:http').RequestListener | undefined;
const http = createServer((req, res) => {
    if (onRequest) return onRequest(req, res);
    res.setHeader('Content-Type', 'application/json');
    res.end(JSON.stringify({ data: req.url?.endsWith('?kind=embedding') ? embeddingItems : items }));
});

beforeAll(async () => {
    // Server imports also initialize services that use homedir() directly.
    Object.assign(process.env, { HOME: dir, USERPROFILE: dir, ALMA_DATA_DIR: dir, ALMA_TEST_AUTH_BASE: 'http://127.0.0.1' });
    delete process.env.ALMA_TEST_MODELS_DEV;
    expect(homedir()).toBe(dir);
    for (const key of Object.keys(process.env)) if (key.startsWith('ALMA_GO_')) delete process.env[key];
    process.env.ALMA_GO_BRIDGE_SECRET = bridgeSecret;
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

// Exercise the real request handlers without starting unrelated boot services or external integrations.
async function routes(timeoutMs = 2000) {
    const { default: express } = await import('express');
    const app = express();
    app.use(express.json());
    app.post('/:id/fetch', api['fetchProviderModels'].bind(api));
    app.put('/:id', api['updateProvider'].bind(api));
    app.put('/:id/models', api['updateProviderModels'].bind(api));
    app.post('/', api['createProvider'].bind(api));
    const listener = app.listen(0, '127.0.0.1');
    await once(listener, 'listening');
    const address = listener.address();
    if (!address || typeof address === 'string') throw new Error('No route listener');
    return {
        send: (path: string, body?: object) =>
            fetch(`http://127.0.0.1:${address.port}/${path}`, {
                method: path && body ? 'PUT' : 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(body),
                signal: AbortSignal.timeout(timeoutMs),
            }),
        close: () => listener.close(),
    };
}
const stored = (id: string) => db.getProviderByIdFromDatabaseOnly(id)!.availableModels;

it('rejects a downgrade even if the host and port do not change', async () => {
    const { isCatalogDestination } = await import('./catalog-http');
    const origin = 'https://127.0.0.1';
    expect(isCatalogDestination(new URL('https://127.0.0.1:443/models'), origin)).toBe(true);
    expect(isCatalogDestination(new URL('http://127.0.0.1:443/models'), origin)).toBe(false);
});

it('shares only identical tenant requests in one pass and rejects a change of origin', async () => {
    const { createProviderModelSyncScheduler } = await import('./provider-model-sync');
    const direct = db.createProvider('Direct', 'custom', 'fixture', `${url}/safe/v1///`);
    const agent = db.createProvider('ACP', 'acp', '');
    const other = db.createProvider('Other', 'custom', 'fixture', direct.baseURL!);
    const foreign = db.createProvider('Foreign', 'custom', 'fixture', `${url}/foreign/v1`);
    const providers = [direct, agent, other, foreign];
    db.updateProvider(agent.id, { acpApiProviderId: direct.id, acpCommand: 'claude-code-acp' });
    for (const p of [direct, other, foreign]) {
        db.updateProvider(p.id, { apiFormat: 'anthropic', customHeaders: JSON.stringify({ 'X-Tenant': p === other ? 'two' : 'one' }) });
    }
    let crossed = 0;
    const second = createServer((_, res) => {
        crossed++;
        res.end('{"data":[{"id":"foreign"}]}');
    });
    second.listen(0, '127.0.0.1');
    await once(second, 'listening');
    const address = second.address();
    if (!address || typeof address === 'string') throw new Error('No second listener');
    const seen: string[] = [];
    onRequest = (req, res) => {
        if (req.url === '/same') {
            seen.push(`${req.headers['x-api-key']}:${req.headers['x-tenant']}`);
            return res.end(JSON.stringify({ data: [{ id: req.headers['x-tenant'] }] }));
        }
        res.writeHead(307, { Location: req.url === '/safe/v1/models' ? '/same' : `http://127.0.0.1:${address.port}/` });
        res.end();
    };
    const clock = createProviderModelSyncScheduler({
        listProviders: () => providers,
        syncProvider: (key, signal, responses) => api['syncProviderModelsInBackground'](key, signal, responses),
    });
    try {
        clock.start();
        await clock.runNow();
        expect(crossed).toBe(0);
        expect(seen.sort()).toEqual(['fixture:one', 'fixture:two']);
        expect(providers.map(p => stored(p.id)[0]?.id)).toEqual(['one', 'one', 'two', undefined]);
        await clock.runNow();
        expect(seen).toHaveLength(4);
    } finally {
        clock.stop();
        second.close();
        onRequest = undefined;
    }
});

it('uses the Z.ai Coding Plan endpoint for a Claude Code link without a custom base', async () => {
    const { linkedCatalogRequest } = await import('./provider-catalog');
    const provider = db.createProvider('Plan', 'zai-coding-plan', 'fixture');
    expect(linkedCatalogRequest('claude-code-acp', provider)?.urls).toEqual(['https://api.z.ai/api/coding/paas/v4/models']);
});

it('uses the configured linked endpoint or refuses the link before discovery', async () => {
    const route = await routes();
    const paths: string[] = [];
    onRequest = (req, res) => {
        paths.push(`${req.url}:${req.headers['x-api-key'] ?? req.headers.authorization}`);
        res.end('{"data":[{"id":"listed"}]}');
    };
    try {
        for (const [type, base, status] of [
            ['zai-coding-plan', '/zai/', 200],
            ['custom', '', 502],
            ['custom', '/tenant/v1/', 200],
            ['anthropic', '/tenant', 200],
            ['anthropic', '/tenant/v1/', 200],
        ] as const) {
            const link = db.createProvider('Link', type, 'fixture', base ? url + base : undefined);
            const { id } = db.createProvider('Agent', 'acp', '');
            db.updateProvider(id, { acpCommand: 'claude-code-acp', acpApiProviderId: link.id });
            expect((await route.send(`${id}/fetch`)).status).toBe(status);
        }
        expect(paths).toEqual(['/zai/models:Bearer fixture', '/tenant/v1/models:Bearer fixture', '/tenant/v1/models:fixture', '/tenant/v1/models:fixture']);
    } finally {
        onRequest = undefined;
        route.close();
    }
});

it('allows PUT before HTTP returns and aborts a slow body on owner replacement', async () => {
    const { startProviderModelSync, stopProviderModelSync } = await import('./provider-model-sync');
    const { id } = db.createProvider('Slow', 'custom', 'test', url);
    const route = await routes();
    let respond!: () => void;
    let closed!: Promise<unknown>;
    const entered = new Promise<void>(resolve => {
        onRequest = (_, res) => {
            closed = once(res, 'close');
            res.write('{"data":[');
            respond = () => res.end('{"id":"stale"}]}');
            resolve();
        };
    });
    const input = {
        listProviders: () => [{ id, enabled: true }],
        syncProvider: (key: string, signal: AbortSignal) => api['syncProviderModelsInBackground'](key, signal),
        initialDelayMs: 1,
    };
    try {
        startProviderModelSync(input, false);
        await entered;
        expect((await route.send(id, { name: 'Edited' })).status).toBe(200);
        startProviderModelSync(input, true);
        await closed;
        expect(stored(id)).toEqual([]);
        onRequest = undefined;
        items = [{ id: 'fresh' }];
        startProviderModelSync(input, false);
        await expect.poll(() => stored(id)[0]?.id).toBe('fresh');
    } finally {
        stopProviderModelSync();
        respond?.();
        onRequest = undefined;
        route.close();
    }
});

it('rejects a stale linked manual response and keeps the coder fallback on reorder', async () => {
    const link = db.createProvider('Source', 'custom', 'test', `${url}/tenant/v1/`);
    const { id } = db.createProvider('Agent', 'acp', '');
    db.updateProvider(id, { acpApiProviderId: link.id, acpCommand: 'codex-acp' });
    db.updateProviderAvailableModels(id, [{ id: 'chosen', name: 'Chosen' }]);
    const route = await routes();
    try {
        onRequest = (_, res) => {
            db.updateProvider(link.id, { apiKey: 'changed' });
            res.end('{"data":[{"id":"stale"}]}');
        };
        expect((await route.send(`${id}/fetch`)).status).toBe(409);
        expect(stored(id)[0].id).toBe('chosen');
        onRequest = undefined;
        items = [{ id: 'new' }, { id: 'chosen' }];
        await refresh(id);
        expect(stored(id).map(m => m.id)).toEqual(['chosen', 'new']);
    } finally {
        onRequest = undefined;
        route.close();
    }
});

it.each(['default', 'withdrawn'])('does not select a model for the coder after background discovery: %s', async previous => {
    const { resolveCoderExecutionStrategy } = await import('./tools/agentExecutor');
    const link = db.createProvider('Gateway', 'custom', 'fixture', url);
    const { id } = db.createProvider('Agent', 'acp', '');
    db.updateProvider(id, { acpApiProviderId: link.id, acpCommand: 'codex-acp' });
    if (previous !== 'default') db.updateProviderAvailableModels(id, [{ id: previous, name: previous }]);
    const settings = db.getSettings()?.settingsData ?? '{}';
    const route = await routes();
    try {
        db.saveSettings(JSON.stringify({ chat: { coderAgentProviderId: id } }));
        const pick = (model?: string) =>
            resolveCoderExecutionStrategy({
                id: 'task',
                description: 'Task',
                prompt: 'Task',
                subagentType: 'coder',
                status: 'running',
                createdAt: '',
                updatedAt: '',
                model,
            });
        expect(await pick()).toMatchObject({ kind: 'acp', modelId: previous });
        for (const next of ['first', 'second']) {
            items = [{ id: next }];
            await refresh(id);
            expect(stored(id)[0].id).toBe(next);
            expect(await pick()).toMatchObject({ modelId: previous });
        }
        const options = { id: 'second', acpFallbackModelId: 'injected', providerOptions: { x: 1 } };
        expect((await route.send(`${id}/models`, { models: [], availableModels: [options] })).status).toBe(200);
        expect(await pick()).toMatchObject({ modelId: previous });
        expect(await pick(`${id}:explicit`)).toMatchObject({ modelId: 'explicit' });
        expect((await route.send(`${id}/fetch`)).status).toBe(200);
        expect(await pick()).toMatchObject({ modelId: 'second' });
        db.updateProviderModels(id, ['chosen']);
        await refresh(id);
        expect(await pick()).toMatchObject({ modelId: 'chosen' });
    } finally {
        db.saveSettings(settings);
        route.close();
    }
});

it.each([false, true])('does not replace a manual fetch with an earlier shared response (replay: %s)', async replay => {
    const { createProviderModelSyncScheduler } = await import('./provider-model-sync');
    const providers = ['A', 'B'].map(name => db.createProvider(name, 'openai', 'fixture', url));
    const route = await routes();
    if (replay) {
        items = [{ id: 'manual' }];
        expect((await route.send(`${providers[1].id}/fetch`)).status).toBe(200);
        expect(stored(providers[1].id)[0].id).toBe('manual');
    }
    let release!: () => void;
    let calls = 0;
    const first = new Promise<void>(resolve => {
        onRequest = (_, res) => {
            if (++calls > 1) return res.end('{"data":[{"id":"manual"}]}');
            release = () => res.end('{"data":[{"id":"earlier"}]}');
            resolve();
        };
    });
    const clock = createProviderModelSyncScheduler({
        listProviders: () => providers,
        syncProvider: (id, signal, responses) => api['syncProviderModelsInBackground'](id, signal, responses),
    });
    try {
        clock.start();
        const pass = clock.runNow();
        await first;
        const changes = db['sqlite']!.prepare('SELECT total_changes()').pluck();
        const before = changes.get();
        expect((await route.send(`${providers[1].id}/fetch`)).status).toBe(200);
        if (replay) expect(changes.get()).toBe(before);
        release();
        await pass;
        expect(providers.map(p => stored(p.id)[0].id)).toEqual(['earlier', 'manual']);
        expect(calls).toBe(2);
    } finally {
        clock.stop();
        onRequest = undefined;
        route.close();
    }
});

it.each(['google', 'anthropic', 'linked', 'custom'] as const)('follows each key’s cursor before merging %s models', async type => {
    const route = await routes();
    const source = db.createProvider('Source', type === 'linked' ? 'anthropic' : type, 'a,b', `${url}/tenant/v1`);
    if (type === 'custom') db.updateProvider(source.id, { apiFormat: 'anthropic' });
    const { id } = type === 'linked' ? db.createProvider('Agent', 'acp', '') : source;
    if (type === 'linked') db.updateProvider(id, { acpCommand: 'claude-code-acp', acpApiProviderId: source.id });
    const google = type === 'google';
    const seen: string[] = [];
    onRequest = (req, res) => {
        const page = new URL(req.url!, url);
        const key = req.headers[google ? 'x-goog-api-key' : 'x-api-key'];
        const cursor = page.searchParams.get(google ? 'pageToken' : 'after_id');
        if (page.pathname !== '/tenant/v1/models' || (google ? page.searchParams.get('key') !== key : req.headers['anthropic-version'] !== '2023-06-01')) {
            return res.writeHead(400).end();
        }
        seen.push(`${key}:${cursor ?? ''}`);
        if (google) {
            return res.end(JSON.stringify({ models: [{ name: `models/${key}${cursor ? 2 : 1}` }], nextPageToken: cursor ? undefined : `${key}+&/` }));
        }
        const model = cursor ? `${key}2` : `${key}+&/`;
        res.end(JSON.stringify({ data: [{ id: model }], has_more: !cursor, last_id: model }));
    };
    try {
        const expected = google ? ['a1', 'a2', 'b1', 'b2'] : ['a+&/', 'a2', 'b+&/', 'b2'];
        const response = await route.send(`${id}/fetch`);
        expect((await response.json()).data).toEqual(expected);
        expect(stored(id).map(m => m.id)).toEqual(expected);
        db.updateProviderAvailableModels(id, []);
        await refresh(id);
        expect(stored(id).map(m => m.id)).toEqual(expected);
        expect(seen.sort()).toEqual(['a:', 'a:', 'a:a+&/', 'a:a+&/', 'b:', 'b:', 'b:b+&/', 'b:b+&/']);
    } finally {
        onRequest = undefined;
        route.close();
    }
});

it('keeps the old catalog on a repeated cursor or a damaged continuation', async () => {
    const { id } = db.createProvider('Paged', 'anthropic', 'fixture', url);
    const old = [{ id: 'old', name: 'Old' }];
    db.updateProviderAvailableModels(id, old);
    const page = { data: [{ id: 'next' }], has_more: true, last_id: 'next' };
    try {
        for (const body of [page, { data: [null] }, { data: [] }, { data: [{ id: 'bad' }], nextPageToken: 'other' }]) {
            let calls = 0;
            onRequest = (_, res) => res.end(JSON.stringify(++calls === 1 ? page : body));
            await refresh(id);
            expect(calls).toBe(2);
            expect(stored(id)).toEqual(old);
        }
    } finally {
        onRequest = undefined;
    }
});

it('keeps the stored catalog when pagination is cancelled or never ends', async () => {
    const { id } = db.createProvider('Paged', 'google', 'fixture', url);
    const old = [{ id: 'old', name: 'Old' }];
    db.updateProviderAvailableModels(id, old);
    try {
        for (const limit of [2, 100]) {
            const controller = new AbortController();
            let calls = 0;
            onRequest = (_, res) => {
                calls++;
                if (limit === 2 && calls === 2) controller.abort();
                res.end(JSON.stringify({ models: [{ name: `models/${calls}` }], nextPageToken: calls <= limit ? String(calls) : undefined }));
            };
            await api['syncProviderModelsInBackground'](id, controller.signal);
            expect(calls).toBe(limit);
            expect(stored(id)).toEqual(old);
        }
    } finally {
        onRequest = undefined;
    }
});

it('does not return a first key as the entire catalog when the second key loses a page', async () => {
    const route = await routes();
    const { id } = db.createProvider('Mixed', 'anthropic', 'a,b', url);
    const old = [{ id: 'old', name: 'Old' }];
    db.updateProviderAvailableModels(id, old);
    let calls = 0;
    onRequest = (req, res) => {
        calls++;
        if (req.headers['x-api-key'] === 'a') return res.end('{"data":[{"id":"first"}]}');
        if (req.url === '/models?after_id=next') return res.writeHead(404).end();
        res.end('{"data":[{"id":"next"}],"has_more":true,"last_id":"next"}');
    };
    try {
        expect((await route.send(`${id}/fetch`)).ok).toBe(false);
        expect(calls).toBe(3);
        expect(stored(id)).toEqual(old);
    } finally {
        onRequest = undefined;
        route.close();
    }
});

it.each(['custom', 'openrouter'] as const)('does not hide a later key’s partial %s list', async type => {
    const route = await routes();
    const { id } = db.createProvider('Mixed', type, 'a,b', url);
    const old = [{ id: 'old', name: 'Old' }];
    db.updateProviderAvailableModels(id, old);
    const seen = new Set<string>();
    onRequest = (req, res) => {
        const auth = req.headers.authorization!;
        seen.add(auth);
        if (type === 'openrouter' && auth === 'Bearer b' && req.url === '/images/models') return res.writeHead(404).end();
        res.end(JSON.stringify({ data: [{ id: 'new' }], has_more: type === 'custom' && auth === 'Bearer b' }));
    };
    try {
        const response = await route.send(`${id}/fetch`);
        expect(seen).toEqual(new Set(['Bearer a', 'Bearer b']));
        if (type === 'openrouter') expect(await response.json()).toMatchObject({ preview: true, warning: expect.stringMatching(/\S/) });
        expect(stored(id)).toEqual(old);
    } finally {
        onRequest = undefined;
        route.close();
    }
});

it('refreshes only the detected protocol on manual models after an options PUT', async () => {
    const route = await routes();
    const { id } = db.createProvider('Gateway', 'custom', 'fixture', url);
    db.updateProviderAvailableModels(id, [
        { id: 'auto', name: 'Mine', isManual: true },
        { id: 'legacy', name: 'Legacy', isManual: true, apiFormat: 'openai-responses' },
    ]);
    try {
        items = [{ id: 'auto', native_endpoints: ['/responses'] }, { id: 'legacy' }];
        expect((await route.send(`${id}/fetch`)).status).toBe(200);
        expect(stored(id).map(m => m.apiFormat)).toEqual(['openai-responses', 'openai-responses']);
        const availableModels = [
            { id: 'auto', isManual: true, apiFormat: 'openai-responses' },
            { id: 'legacy', isManual: true, apiFormatDetected: true },
        ];
        expect((await route.send(`${id}/models`, { models: [], availableModels })).status).toBe(200);
        items = [{ id: 'auto', native_endpoints: ['/chat/completions'] }, { id: 'legacy' }];
        await refresh(id);
        expect(stored(id).map(m => m.apiFormat)).toEqual([undefined, 'openai-responses']);
    } finally {
        route.close();
    }
});

it('labels DeepSeek fallback suggestions as a preview without replacing the catalog', async () => {
    const route = await routes(5000); // Allow the real 503 retry backoff.
    const { id } = db.createProvider('DeepSeek', 'deepseek', 'fixture', url);
    const old = [{ id: 'old', name: 'Old' }];
    db.updateProviderAvailableModels(id, old);
    onRequest = (_, res) => res.writeHead(503).end();
    try {
        const response = await route.send(`${id}/fetch`);
        expect(response.status).toBe(200);
        expect(stored(id)).toEqual(old);
        expect(await response.json()).toMatchObject({ data: expect.arrayContaining([expect.stringMatching(/^deepseek-/)]), preview: true });
    } finally {
        onRequest = undefined;
        route.close();
    }
});

it.each(['custom', 'openai'] as const)('merges linked Codex keys only on manual fetch and previews partial %s lists', async type => {
    const route = await routes();
    const link = db.createProvider('Link', type, 'one,two', `${url}/v1`);
    const { id } = db.createProvider('Agent', 'acp', '');
    db.updateProvider(id, { acpCommand: 'codex-acp', acpApiProviderId: link.id });
    const seen: string[] = [];
    let partial = false;
    onRequest = (req, res) => {
        seen.push(req.headers.authorization ?? '');
        if (req.headers.authorization === 'Bearer one') return res.end('{"data":[{"id":"shared"},{"id":"first"}]}');
        if (req.headers.authorization !== 'Bearer two' || partial) return res.writeHead(401).end();
        res.end('{"data":[{"id":"second"},{"id":"shared"}]}');
    };
    try {
        await refresh(id);
        expect(seen).toEqual([]);
        const response = await route.send(`${id}/fetch`);
        expect(response.status).toBe(200);
        const full = await response.json();
        expect(full.preview).toBeUndefined();
        expect(full.data).toEqual(['shared', 'first', 'second']);
        const previous = stored(id);
        expect(previous.map(m => m.id)).toEqual(full.data);
        partial = true;
        const preview = await route.send(`${id}/fetch`);
        expect(await preview.json()).toMatchObject({ data: ['shared', 'first'], preview: true, warning: expect.stringMatching(/\S/) });
        expect(stored(id)).toEqual(previous);
        expect(seen).toEqual(['Bearer one', 'Bearer two', 'Bearer one', 'Bearer two']);
    } finally {
        onRequest = undefined;
        route.close();
    }
});

it('labels partial OpenRouter results as a preview and keeps the full catalog', async () => {
    const route = await routes();
    const { id } = db.createProvider('Router', 'openrouter', 'fixture', url);
    const old = [{ id: 'old', name: 'Old' }];
    db.updateProviderAvailableModels(id, old);
    onRequest = (req, res) => (req.url === '/images/models' ? res.writeHead(404).end() : res.end('{"data":[{"id":"chat"}]}'));
    try {
        const response = await route.send(`${id}/fetch`);
        expect(await response.json()).toMatchObject({ data: ['chat'], preview: true, warning: expect.stringMatching(/\S/) });
        expect(stored(id)).toEqual(old);
    } finally {
        onRequest = undefined;
        route.close();
    }
});

it('keeps mixed OpenCode rows and paged manual results out of storage', async () => {
    const route = await routes();
    try {
        for (const type of ['opencode-go', 'custom', 'openrouter'] as const) {
            const { id } = db.createProvider('Manual', type, 'test', url);
            const original = [{ id: 'old', name: 'Old' }];
            db.updateProviderAvailableModels(id, original);
            onRequest = (_, res) => res.end(type !== 'opencode-go' ? '{"data":[{"id":"first"}],"has_more":true}' : '{"data":[{"id":"first"},null]}');
            await route.send(`${id}/fetch`);
            expect(stored(id)).toEqual(original);
        }
    } finally {
        onRequest = undefined;
        route.close();
    }
});

it('refreshes both connector writes and does not schedule a refresh from its own commit', async () => {
    const { startProviderModelSync, stopProviderModelSync } = await import('./provider-model-sync');
    const route = await routes();
    const id = 'magpie';
    let requests = 0;
    onRequest = (req, res) => {
        if (req.url?.includes('kind=embedding')) return res.end('{"data":[]}');
        requests++;
        res.end(JSON.stringify({ data: [{ id: `chat-${requests}` }] }));
    };
    // Replace the connector's fixed address with our ephemeral listener before the delayed read.
    startProviderModelSync(
        {
            listProviders: () => [db.getProviderByIdFromDatabaseOnly(id)!],
            syncProvider: (key, signal, responses) => api['syncProviderModelsInBackground'](key, signal, responses),
        },
        false
    );
    try {
        for (const attempt of [1, 2]) {
            const result = await route.send('', { name: 'Magpie', type: 'openai', apiKey: 'fixture', baseURL: 'http://127.0.0.1:3425/v1' });
            expect(result.status).toBe(201);
            db.updateProvider(id, { baseURL: url });
            await expect.poll(() => stored(id)[0]?.id, { timeout: 2500 }).toBe(`chat-${attempt}`);
        }
        // A Go PUT reaches the same Node clock via the authenticated internal route, not a WS broadcast.
        const bridge = api['app'].listen(0, '127.0.0.1');
        try {
            await once(bridge, 'listening');
            const address = bridge.address();
            if (!address || typeof address === 'string') throw new Error('No bridge listener');
            const result = await fetch(`http://127.0.0.1:${address.port}/__alma_go/providers-written`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json', 'X-Alma-Go-Secret': bridgeSecret },
                body: JSON.stringify({ magpieChanged: true }),
            });
            expect(result.status).toBe(200);
            await expect.poll(() => stored(id)[0]?.id, { timeout: 2500 }).toBe('chat-3');
        } finally {
            bridge.close();
        }
        await new Promise(resolve => setTimeout(resolve, 1150));
        expect(requests).toBe(3);
    } finally {
        stopProviderModelSync();
        onRequest = undefined;
        route.close();
    }
});

it('keeps settings from duplicate rows, preferring the first value even after a short list', async () => {
    const { id } = db.createProvider('Local', 'custom', 'test', url);
    const duplicates = [
        {
            id: 'model-router',
            name: 'Alias',
            isManual: true,
            capabilityOverrides: { contextWindow: 400000, vision: false, pricing: { input: 0 } },
            extraBody: '{"x":1}',
        },
        {
            id: 'model-router',
            name: 'Other',
            capabilityOverrides: { vision: true, streaming: true, pricing: { input: 9, output: 8 } },
            providerOptions: { effort: 'high' },
            extraBody: '{"x":2}',
        },
        { id: 'model-router', name: 'Bare', customHeaders: '{"a":"b"}' },
    ];
    const expected = {
        id: 'model-router',
        name: 'Alias',
        isManual: true,
        capabilityOverrides: { contextWindow: 400000, vision: false, streaming: true, pricing: { input: 0, output: 8 } },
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
