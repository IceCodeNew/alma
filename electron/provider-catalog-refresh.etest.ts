import { once } from 'node:events';
import { mkdtempSync, rmSync } from 'node:fs';
import { createServer, type RequestListener, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { homedir, tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterAll, afterEach, beforeAll, expect, it } from 'vitest';
import { WebSocket, WebSocketServer } from 'ws';
import { createProviderModelSyncScheduler, startProviderModelSync, stopProviderModelSync, type ProviderModelSyncScheduler } from './provider-model-sync';

const dir = mkdtempSync(join(tmpdir(), 'catalog-refresh-'));
const previousEnv = { ...process.env };
const bridgeSecret = crypto.randomUUID();
const OLD = [{ id: 'old', name: 'Old' }];
const M = 'model-router';
let db: typeof import('./database-sqlite').databaseService;
let api: import('./server').APIServer;
let catalogMod: typeof import('./provider-catalog');
let httpMod: typeof import('./catalog-http');
let agentMod: typeof import('./tools/agentExecutor');
let url = '';
let routeUrl = '';
let routeListener: Server;
let items: unknown[] = [];
let embeddingItems: unknown[] = [];
let onRequest: RequestListener | undefined;

const http = createServer((req, res) => {
    if (onRequest) return onRequest(req, res);
    res.setHeader('Content-Type', 'application/json');
    res.end(JSON.stringify({ data: req.url?.endsWith('?kind=embedding') ? embeddingItems : items }));
});

const deferred = () => {
    let resolve!: () => void;
    return { promise: new Promise<void>(r => (resolve = r)), resolve };
};

async function listen(srv: Server) {
    srv.listen(0, '127.0.0.1');
    await once(srv, 'listening');
    return `http://127.0.0.1:${(srv.address() as AddressInfo).port}`;
}

beforeAll(async () => {
    Object.assign(process.env, { HOME: dir, USERPROFILE: dir, ALMA_DATA_DIR: dir, ALMA_TEST_AUTH_BASE: 'http://127.0.0.1' });
    delete process.env.ALMA_TEST_MODELS_DEV;
    expect(homedir()).toBe(dir);
    for (const key of Object.keys(process.env)) if (key.startsWith('ALMA_GO_')) delete process.env[key];
    process.env.ALMA_GO_BRIDGE_SECRET = bridgeSecret;
    db = (await import('./database-sqlite')).databaseService;
    Object.assign(db, { dbPath: join(dir, 'catalog.db') });
    await db.initialize();
    api = new (await import('./server')).APIServer(0);
    [catalogMod, httpMod, agentMod] = await Promise.all([import('./provider-catalog'), import('./catalog-http'), import('./tools/agentExecutor')]);
    url = await listen(http);
    routeListener = api['app'].listen(0, '127.0.0.1');
    await once(routeListener, 'listening');
    routeUrl = `http://127.0.0.1:${(routeListener.address() as AddressInfo).port}`;
}, 30000);

afterEach(() => {
    onRequest = undefined;
    embeddingItems = [];
});

afterAll(() => {
    routeListener?.close();
    http.close();
    db?.close();
    for (const key of Object.keys(process.env)) if (!(key in previousEnv)) delete process.env[key];
    Object.assign(process.env, previousEnv);
    rmSync(dir, { recursive: true, force: true });
});

const refresh = (id: string, signal = new AbortController().signal, responses?: import('./catalog-http').CatalogResponses) =>
    api['syncProviderModelsInBackground'](id, signal, responses);
const stored = (id: string) => db.getProviderByIdFromDatabaseOnly(id)!.availableModels;
const ids = (id: string) => stored(id).map(m => m.id);
const setAvail = (id: string, list: unknown[]) => db.updateProviderAvailableModels(id, list as never);
const totalChanges = () => db['sqlite']!.prepare('SELECT total_changes()').pluck().get();
const syncItems = async (id: string, next: unknown[]) => {
    items = next;
    await refresh(id);
    return stored(id);
};
const send = (path: string, body?: object, timeoutMs = 2000) => {
    const endpoint = path.startsWith('/') ? path : `/api/providers${path ? `/${path}` : ''}`;
    const method = path && body ? 'PUT' : 'POST';
    return fetch(`${routeUrl}${endpoint}`, {
        method,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
        signal: AbortSignal.timeout(timeoutMs),
    });
};
const statusOf = async (path: string, body?: object) => (await send(path, body)).status;
const sendJson = async (path: string, body?: object, timeoutMs = 2000) => (await send(path, body, timeoutMs)).json();
type ProviderType = Parameters<typeof db.createProvider>[1];
const seed = (type: ProviderType, key = 'fixture', base: string | undefined = url, avail?: unknown[]) => {
    const prov = db.createProvider('P', type, key, base);
    if (avail) setAvail(prov.id, avail);
    return prov;
};
const linkAgent = (type: ProviderType, key: string, base: string | undefined, acpCommand: string) => {
    const link = db.createProvider('Link', type, key, base);
    const agent = db.createProvider('Agent', 'acp', '');
    db.updateProvider(agent.id, { acpCommand, acpApiProviderId: link.id });
    return { link, id: agent.id };
};
async function withClock(providers: Array<{ id: string; enabled?: boolean | null }>, fn: (c: ProviderModelSyncScheduler) => Promise<void>) {
    const clock = createProviderModelSyncScheduler({ listProviders: () => providers, syncProvider: (k, s, r) => refresh(k, s, r) });
    clock.start();
    try {
        await fn(clock);
    } finally {
        clock.stop();
    }
}

it('rejects a downgrade even if the host and port do not change', () => {
    expect(httpMod.isCatalogDestination(new URL('https://127.0.0.1:443/models'), 'https://127.0.0.1')).toBe(true);
    expect(httpMod.isCatalogDestination(new URL('http://127.0.0.1:443/models'), 'https://127.0.0.1')).toBe(false);
});

it('shares only identical tenant requests in one pass and rejects a change of origin', async () => {
    const direct = seed('custom', 'fixture', `${url}/safe/v1///`);
    const agent = db.createProvider('ACP', 'acp', '');
    const other = seed('custom', 'fixture', direct.baseURL!);
    const foreign = seed('custom', 'fixture', `${url}/foreign/v1`);
    const providers = [direct, agent, other, foreign];
    db.updateProvider(agent.id, { acpApiProviderId: direct.id, acpCommand: 'claude-code-acp' });
    for (const p of [direct, other, foreign])
        db.updateProvider(p.id, { apiFormat: 'anthropic', customHeaders: JSON.stringify({ 'X-Tenant': p === other ? 'two' : 'one' }) });
    let crossed = 0;
    const second = createServer((_, res) => {
        crossed++;
        res.end('{"data":[{"id":"foreign"}]}');
    });
    const foreignUrl = await listen(second);
    const seen: string[] = [];
    onRequest = (req, res) => {
        if (req.url === '/same') {
            seen.push(`${req.headers['x-api-key']}:${req.headers['x-tenant']}`);
            return res.end(JSON.stringify({ data: [{ id: req.headers['x-tenant'] }] }));
        }
        res.writeHead(307, { Location: req.url === '/safe/v1/models' ? '/same' : `${foreignUrl}/` }).end();
    };
    try {
        await withClock(providers, async clock => {
            await clock.runNow();
            expect(crossed).toBe(0);
            expect(seen.sort()).toEqual(['fixture:one', 'fixture:two']);
            expect(providers.map(p => stored(p.id)[0]?.id)).toEqual(['one', 'one', 'two', undefined]);
            await clock.runNow();
            expect(seen).toHaveLength(4);
        });
    } finally {
        second.close();
    }
});

it('uses the Z.ai Coding Plan endpoint or configured linked endpoints and refuses unconfigured links', async () => {
    const zai = catalogMod.linkedCatalogRequest('claude-code-acp', db.createProvider('Plan', 'zai-coding-plan', 'fixture'));
    expect(zai?.urls).toEqual(['https://api.z.ai/api/coding/paas/v4/models']);
    const paths: string[] = [];
    onRequest = (req, res) => {
        paths.push(`${req.url}:${req.headers['x-api-key'] ?? req.headers.authorization}`);
        res.end('{"data":[{"id":"listed"}]}');
    };
    const cases: Array<[ProviderType, string, number]> = [
        ['zai-coding-plan', '/zai/', 200],
        ['custom', '', 502],
        ['custom', '/tenant/v1/', 200],
        ['anthropic', '/tenant', 200],
        ['anthropic', '/tenant/v1/', 200],
    ];
    for (const [type, base, code] of cases) {
        const { id } = linkAgent(type, 'fixture', base ? url + base : undefined, 'claude-code-acp');
        expect(await statusOf(`${id}/models/fetch`)).toBe(code);
    }
    expect(paths).toEqual(['/zai/models:Bearer fixture', '/tenant/v1/models:Bearer fixture', '/tenant/v1/models:fixture', '/tenant/v1/models:fixture']);
});

it('allows PUT before HTTP returns and aborts a slow body on owner replacement', async () => {
    const { id } = seed('custom', 'test');
    let respond!: () => void;
    let closed!: Promise<unknown>;
    const entered = deferred();
    onRequest = (_, res) => {
        closed = once(res, 'close');
        res.write('{"data":[');
        respond = () => res.end('{"id":"stale"}]}');
        entered.resolve();
    };
    const input = { listProviders: () => [{ id, enabled: true }], syncProvider: (k: string, s: AbortSignal) => refresh(k, s), initialDelayMs: 1 };
    try {
        startProviderModelSync(input, false);
        await entered.promise;
        expect(await statusOf(id, { name: 'Edited' })).toBe(200);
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
    }
});

it('rejects a stale linked manual response and keeps the coder fallback on reorder', async () => {
    const { link, id } = linkAgent('custom', 'test', `${url}/tenant/v1/`, 'codex-acp');
    setAvail(id, [{ id: 'chosen', name: 'Chosen' }]);
    onRequest = (_, res) => {
        db.updateProvider(link.id, { apiKey: 'changed' });
        res.end('{"data":[{"id":"stale"}]}');
    };
    expect(await statusOf(`${id}/models/fetch`)).toBe(409);
    expect(ids(id)).toEqual(['chosen']);
    onRequest = undefined;
    await syncItems(id, [{ id: 'new' }, { id: 'chosen' }]);
    expect(ids(id)).toEqual(['chosen', 'new']);
});

it.each(['default', 'withdrawn'])('does not select a model for the coder after background discovery: %s', async previous => {
    const { id } = linkAgent('custom', 'fixture', url, 'codex-acp');
    if (previous !== 'default') setAvail(id, [{ id: previous, name: previous }]);
    const settings = db.getSettings()?.settingsData ?? '{}';
    const baseTask = { id: 'task', description: 'Task', prompt: 'Task', subagentType: 'coder', status: 'running', createdAt: '', updatedAt: '' } as const;
    const pick = (model?: string) => agentMod.resolveCoderExecutionStrategy({ ...baseTask, model });
    try {
        db.saveSettings(JSON.stringify({ chat: { coderAgentProviderId: id } }));
        expect(await pick()).toMatchObject({ kind: 'acp', modelId: previous });
        for (const next of ['first', 'second']) {
            await syncItems(id, [{ id: next }]);
            expect(ids(id)).toEqual([next]);
            expect(await pick()).toMatchObject({ modelId: previous });
        }
        const optModels = [{ id: 'second', acpFallbackModelId: 'injected', providerOptions: { x: 1 } }];
        expect(await statusOf(`${id}/models`, { models: [], availableModels: optModels })).toBe(200);
        expect(await pick()).toMatchObject({ modelId: previous });
        expect(await pick(`${id}:explicit`)).toMatchObject({ modelId: 'explicit' });
        expect(await statusOf(`${id}/models/fetch`)).toBe(200);
        expect(await pick()).toMatchObject({ modelId: 'second' });
        db.updateProviderModels(id, ['chosen']);
        await refresh(id);
        expect(await pick()).toMatchObject({ modelId: 'chosen' });
    } finally {
        db.saveSettings(settings);
    }
});

it.each([false, true])('does not replace a manual fetch with an earlier shared response (replay: %s)', async replay => {
    const providers = ['A', 'B'].map(name => db.createProvider(name, 'openai', 'fixture', url));
    if (replay) {
        items = [{ id: 'manual' }];
        expect(await statusOf(`${providers[1].id}/models/fetch`)).toBe(200);
        expect(ids(providers[1].id)).toEqual(['manual']);
    }
    let release!: () => void;
    let calls = 0;
    const first = deferred();
    onRequest = (_, res) => {
        if (++calls > 1) return res.end('{"data":[{"id":"manual"}]}');
        release = () => res.end('{"data":[{"id":"earlier"}]}');
        first.resolve();
    };
    await withClock(providers, async clock => {
        const pass = clock.runNow();
        await first.promise;
        const before = totalChanges();
        expect(await statusOf(`${providers[1].id}/models/fetch`)).toBe(200);
        if (replay) expect(totalChanges()).toBe(before);
        release();
        await pass;
        expect(providers.map(p => stored(p.id)[0].id)).toEqual(['earlier', 'manual']);
        expect(calls).toBe(2);
    });
});

it.each(['google', 'anthropic', 'linked', 'custom'] as const)('follows each key’s cursor before merging %s models', async type => {
    const source = seed(type === 'linked' ? 'anthropic' : type, 'a,b', `${url}/tenant/v1`);
    if (type === 'custom') db.updateProvider(source.id, { apiFormat: 'anthropic' });
    const { id } = type === 'linked' ? db.createProvider('Agent', 'acp', '') : source;
    if (type === 'linked') db.updateProvider(id, { acpCommand: 'claude-code-acp', acpApiProviderId: source.id });
    const google = type === 'google';
    const seen: string[] = [];
    onRequest = (req, res) => {
        const page = new URL(req.url!, url);
        const key = req.headers[google ? 'x-goog-api-key' : 'x-api-key'];
        const cursor = page.searchParams.get(google ? 'pageToken' : 'after_id');
        const badAuth = google ? page.searchParams.get('key') !== key : req.headers['anthropic-version'] !== '2023-06-01';
        if (page.pathname !== '/tenant/v1/models' || badAuth) return res.writeHead(400).end();
        seen.push(`${key}:${cursor ?? ''}`);
        if (google) return res.end(JSON.stringify({ models: [{ name: `models/${key}${cursor ? 2 : 1}` }], nextPageToken: cursor ? undefined : `${key}+&/` }));
        const model = cursor ? `${key}2` : `${key}+&/`;
        res.end(JSON.stringify({ data: [{ id: model }], has_more: !cursor, last_id: model }));
    };
    const expected = google ? ['a1', 'a2', 'b1', 'b2'] : ['a+&/', 'a2', 'b+&/', 'b2'];
    expect((await sendJson(`${id}/models/fetch`)).data).toEqual(expected);
    expect(ids(id)).toEqual(expected);
    setAvail(id, []);
    await refresh(id);
    expect(ids(id)).toEqual(expected);
    expect(seen.sort()).toEqual(['a:', 'a:', 'a:a+&/', 'a:a+&/', 'b:', 'b:', 'b:b+&/', 'b:b+&/']);
});

it('keeps the old catalog on bad continuations, cancellation, page caps, or lost second-key pages', async () => {
    const { id: anthId } = seed('anthropic', 'fixture', url, OLD);
    const page = { data: [{ id: 'next' }], has_more: true, last_id: 'next' };
    for (const body of [page, { data: [null] }, { data: [] }, { data: [{ id: 'bad' }], nextPageToken: 'other' }]) {
        let calls = 0;
        onRequest = (_, res) => res.end(JSON.stringify(++calls === 1 ? page : body));
        await refresh(anthId);
        expect([calls, stored(anthId)]).toEqual([2, OLD]);
    }
    const { id: googId } = seed('google', 'fixture', url, OLD);
    for (const limit of [2, 100]) {
        const controller = new AbortController();
        let calls = 0;
        onRequest = (_, res) => {
            if (++calls === 2 && limit === 2) controller.abort();
            res.end(JSON.stringify({ models: [{ name: `models/${calls}` }], nextPageToken: calls <= limit ? String(calls) : undefined }));
        };
        await refresh(googId, controller.signal);
        expect([calls, stored(googId)]).toEqual([limit, OLD]);
    }
    const { id: multiId } = seed('anthropic', 'a,b', url, OLD);
    let calls = 0;
    onRequest = (req, res) => {
        calls++;
        if (req.headers['x-api-key'] === 'a') return res.end('{"data":[{"id":"first"}]}');
        if (req.url === '/models?after_id=next') return res.writeHead(404).end();
        res.end(JSON.stringify(page));
    };
    expect((await send(`${multiId}/models/fetch`)).ok).toBe(false);
    expect([calls, stored(multiId)]).toEqual([3, OLD]);
});

it.each(['custom', 'openrouter'] as const)('does not hide a later key’s partial %s list', async type => {
    const { id } = seed(type, 'a,b', url, OLD);
    const seen = new Set<string>();
    onRequest = (req, res) => {
        const auth = req.headers.authorization!;
        seen.add(auth);
        if (type === 'openrouter' && auth === 'Bearer b' && req.url === '/images/models') return res.writeHead(404).end();
        res.end(JSON.stringify({ data: [{ id: 'new' }], has_more: type === 'custom' && auth === 'Bearer b' }));
    };
    const response = await send(`${id}/models/fetch`);
    expect(seen).toEqual(new Set(['Bearer a', 'Bearer b']));
    if (type === 'openrouter') expect(await response.json()).toMatchObject({ preview: true, warning: expect.stringMatching(/\S/) });
    expect(stored(id)).toEqual(OLD);
});

it('refreshes only the detected protocol on manual models after an options PUT', async () => {
    const initial = [
        { id: 'auto', name: 'Mine', isManual: true },
        { id: 'legacy', name: 'Legacy', isManual: true, apiFormat: 'openai-responses' },
    ];
    const { id } = seed('custom', 'fixture', url, initial);
    items = [{ id: 'auto', native_endpoints: ['/responses'] }, { id: 'legacy' }];
    expect(await statusOf(`${id}/models/fetch`)).toBe(200);
    expect(stored(id).map(m => m.apiFormat)).toEqual(['openai-responses', 'openai-responses']);
    const edited = [
        { id: 'auto', isManual: true, apiFormat: 'openai-responses' },
        { id: 'legacy', isManual: true, apiFormatDetected: true },
    ];
    expect(await statusOf(`${id}/models`, { models: [], availableModels: edited })).toBe(200);
    const after = await syncItems(id, [{ id: 'auto', native_endpoints: ['/chat/completions'] }, { id: 'legacy' }]);
    expect(after.map(m => m.apiFormat)).toEqual([undefined, 'openai-responses']);
});

it('labels DeepSeek fallback and partial OpenRouter previews and keeps mixed or paged manual lists out of storage', async () => {
    const { id: dsId } = seed('deepseek', 'fixture', url, OLD);
    onRequest = (_, res) => res.writeHead(503).end();
    const dsRes = await send(`${dsId}/models/fetch`, undefined, 5000);
    expect([dsRes.status, stored(dsId)]).toEqual([200, OLD]);
    expect(await dsRes.json()).toMatchObject({ data: expect.arrayContaining([expect.stringMatching(/^deepseek-/)]), preview: true });
    const { id: orId } = seed('openrouter', 'fixture', url, OLD);
    onRequest = (req, res) => (req.url === '/images/models' ? res.writeHead(404).end() : res.end('{"data":[{"id":"chat"}]}'));
    expect(await sendJson(`${orId}/models/fetch`)).toMatchObject({ data: ['chat'], preview: true, warning: expect.stringMatching(/\S/) });
    expect(stored(orId)).toEqual(OLD);
    for (const type of ['opencode-go', 'custom', 'openrouter'] as const) {
        const { id } = seed(type, 'test', url, OLD);
        onRequest = (_, res) => res.end(type !== 'opencode-go' ? '{"data":[{"id":"first"}],"has_more":true}' : '{"data":[{"id":"first"},null]}');
        await send(`${id}/models/fetch`);
        expect(stored(id)).toEqual(OLD);
    }
});

it.each(['custom', 'openai'] as const)('merges linked Codex keys only on manual fetch and previews partial %s lists', async type => {
    const { id } = linkAgent(type, 'one,two', `${url}/v1`, 'codex-acp');
    const seen: string[] = [];
    let partial = false;
    onRequest = (req, res) => {
        seen.push(req.headers.authorization ?? '');
        if (req.headers.authorization === 'Bearer one') return res.end('{"data":[{"id":"shared"},{"id":"first"}]}');
        if (req.headers.authorization !== 'Bearer two' || partial) return res.writeHead(401).end();
        res.end('{"data":[{"id":"second"},{"id":"shared"}]}');
    };
    await refresh(id);
    expect(seen).toEqual([]);
    const full = await sendJson(`${id}/models/fetch`);
    expect([full.preview, full.data]).toEqual([undefined, ['shared', 'first', 'second']]);
    const previous = stored(id);
    expect(ids(id)).toEqual(full.data);
    partial = true;
    expect(await sendJson(`${id}/models/fetch`)).toMatchObject({ data: ['shared', 'first'], preview: true, warning: expect.stringMatching(/\S/) });
    expect(stored(id)).toEqual(previous);
    expect(seen).toEqual(['Bearer one', 'Bearer two', 'Bearer one', 'Bearer two']);
});

it('refreshes both connector writes and does not schedule a refresh from its own commit', async () => {
    const id = 'magpie';
    let requests = 0;
    onRequest = (req, res) => res.end(req.url?.includes('kind=embedding') ? '{"data":[]}' : JSON.stringify({ data: [{ id: `chat-${++requests}` }] }));
    startProviderModelSync({ listProviders: () => [db.getProviderByIdFromDatabaseOnly(id)!], syncProvider: (k, s, r) => refresh(k, s, r) }, false);
    try {
        for (const attempt of [1, 2]) {
            expect(await statusOf('', { name: 'Magpie', type: 'openai', apiKey: 'fixture', baseURL: 'http://127.0.0.1:3425/v1' })).toBe(201);
            db.updateProvider(id, { baseURL: url });
            await expect.poll(() => stored(id)[0]?.id, { timeout: 2500 }).toBe(`chat-${attempt}`);
        }
        const headers = { 'Content-Type': 'application/json', 'X-Alma-Go-Secret': bridgeSecret };
        expect((await fetch(`${routeUrl}/__alma_go/providers-written`, { method: 'POST', headers, body: '{"magpieChanged":true}' })).status).toBe(200);
        await expect.poll(() => stored(id)[0]?.id, { timeout: 2500 }).toBe('chat-3');
        await new Promise(resolve => setTimeout(resolve, 1150));
        expect(requests).toBe(3);
    } finally {
        stopProviderModelSync();
    }
});

it('keeps duplicate settings, explicit clears, image output, embeddings, and OpenCode Go rows consistent', async () => {
    const base = { id: M, name: 'Alias', isManual: true, extraBody: '{"x":1}' };
    const dup1 = { ...base, capabilityOverrides: { contextWindow: 400000, vision: false, pricing: { input: 0 } } };
    const dup2 = {
        id: M,
        name: 'Other',
        capabilityOverrides: { vision: true, streaming: true, pricing: { input: 9, output: 8 } },
        providerOptions: { effort: 'high' },
        extraBody: '{"x":2}',
    };
    const duplicates = [dup1, dup2, { id: M, name: 'Bare', customHeaders: '{"a":"b"}' }];
    const expected = {
        ...base,
        customHeaders: '{"a":"b"}',
        providerOptions: { effort: 'high' },
        capabilityOverrides: { contextWindow: 400000, vision: false, streaming: true, pricing: { input: 0, output: 8 } },
    };
    const { id: dupId } = seed('custom', 'test', url, duplicates);
    expect(await syncItems(dupId, [{ id: M }])).toMatchObject([expected]);
    setAvail(dupId, duplicates);
    expect(await syncItems(dupId, [{ id: 'gpt-image-1' }])).toMatchObject([{ id: 'gpt-image-1' }, expected]);
    expect(await syncItems(dupId, [{ id: M }])).toMatchObject([expected]);

    const cleared = { customHeaders: null, extraBody: null, imageGenerationMode: null };
    const oldExtras = { id: M, name: 'Router', customHeaders: '{"old":"header"}', extraBody: '{"old":true}', imageGenerationMode: 'async' };
    const { id: clrId } = seed('custom', 'test', url, [{ id: M, name: 'Router', ...cleared }, oldExtras]);
    expect(await syncItems(clrId, [{ id: M, name: 'Router' }])).toMatchObject([{ id: M, ...cleared }]);

    const rows = [
        { id: 'unspecified', modalities: { input: ['text'] } },
        { id: 'chat', kind: 'chat' },
        { id: 'nested', modalities: { output: ['text'] } },
        { id: 'flat', output_modalities: [] },
        { id: 'draw', kind: 'image' },
    ];
    const { id: imgId } = seed(
        'custom',
        'test',
        url,
        rows.map(m => ({ id: m.id, name: m.id, capabilities: { imageOutput: m.id !== 'draw' } }))
    );
    const imgRes = (await syncItems(imgId, rows)).map(m => [m.id, m.capabilities?.imageOutput]);
    expect(imgRes).toEqual([
        ['unspecified', true],
        ['chat', false],
        ['nested', false],
        ['flat', false],
        ['draw', true],
    ]);
    expect(await syncItems(imgId, [{ id: 'chat', name: 'Renamed' }])).toMatchObject([{ id: 'chat', name: 'Renamed', capabilities: { imageOutput: false } }]);

    const { id: embId } = seed('custom', 'test', url, [{ id: 'old', name: 'Old', capabilities: { embedding: true } }]);
    items = [{ id: 'chat', magpie_label: 'Chat' }];
    const next = { id: 'new', kind: 'embedding' };
    for (const bad of [{ kind: 'embedding' }, null, { id: ' ', kind: 'embedding' }]) {
        embeddingItems = [next, bad];
        await refresh(embId);
        expect(stored(embId)).toMatchObject([{ id: 'chat' }, { id: 'old', capabilities: { embedding: true } }]);
    }
    embeddingItems = [{ id: 'drawer', kind: 'image' }, next, next];
    await refresh(embId);
    expect(stored(embId)).toMatchObject([{ id: 'chat' }, { id: 'new', capabilities: { embedding: true } }]);

    const { id: ocgId } = seed('opencode-go', 'test', url, OLD);
    for (const invalid of [null, { id: ' ' }, { modelId: 1 }]) expect(await syncItems(ocgId, [{ id: M }, invalid])).toEqual(OLD);
    expect(await syncItems(ocgId, [{ modelId: M, name: 'First' }, { model_id: M }])).toMatchObject([{ id: M, name: 'First' }]);
});

it.each(['custom', 'openai'] as const)('preserves omitted %s gateway hints over inferred defaults and honors explicit changes', async type => {
    const capabilities = { serviceTiers: ['priority'], reasoning: true, reasoningLevels: ['high'], contextWindow: 500000, maxOutputTokens: 51000 };
    const { id } = seed(type, 'test', url, [{ id: M, name: M, capabilities }]);
    expect((await syncItems(id, [{ id: M }]))[0].capabilities).toMatchObject(capabilities);
    const updated = await syncItems(id, [{ id: M, context_length: 300000, max_completion_tokens: 12000, service_tiers: [], reasoning_levels: [] }]);
    expect(updated[0].capabilities).toMatchObject({ contextWindow: 300000, maxOutputTokens: 12000, serviceTiers: [], reasoningLevels: [] });
});

it('broadcasts one provider update for a committed change and none on rollback or replay', async () => {
    const { id } = seed('custom', 'test');
    const sockets = new WebSocketServer({ server: http });
    const connected = once(sockets, 'connection');
    const client = new WebSocket(url);
    const [peer] = await connected;
    api['providerSyncClients'].add(peer);
    const events: unknown[] = [];
    client.on('message', data => events.push(JSON.parse(data.toString())));
    try {
        const sql = db['sqlite']!;
        sql.exec(`CREATE TRIGGER reject_catalog BEFORE UPDATE OF available_models ON providers BEGIN SELECT RAISE(ABORT, 'blocked'); END`);
        expect(await syncItems(id, [{ id: M }])).toEqual([]);
        sql.exec('DROP TRIGGER reject_catalog');
        const [model] = await syncItems(id, [{ id: M }]);
        expect(model).toMatchObject({ id: M });
        setAvail(id, [{ capabilities: model.capabilities, id: model.id, name: model.name }]);
        const before = totalChanges();
        await refresh(id);
        expect(totalChanges()).toBe(before);
        peer.close();
        await once(client, 'close');
        expect(events).toMatchObject([{ type: 'provider_updated', data: { id } }]);
    } finally {
        api['providerSyncClients'].delete(peer);
        client.terminate();
        sockets.close();
    }
});
