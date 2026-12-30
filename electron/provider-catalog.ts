import { resolveAihubmixOpenAIBaseURL } from '../shared/lib/aihubmix';
import { fetchCatalogList, readCatalog } from './catalog-http';
import type { Provider } from './database-schema';
import type { DatabaseService } from './database-sqlite';
import { gatewayListHeaders, gatewayModelName } from './gateway-model-hints';
import { splitApiKeys } from './multi-key-fetch';
import { linkedOpenRouterModelsRequest } from './openrouter-images';

/** Validate before joining: appending a path to a bare scheme can turn the path into a hostname. */
function catalogBase(value: string): string {
    const base = value.trim().replace(/\/+$/, '');
    if (!/^https?:\/\//i.test(base)) throw new Error('the Base URL must start with http:// or https:// — check that the API key was not pasted into it');
    new URL(base);
    return base;
}

/** A linked consumer must ask for the same tenant and representation as the direct provider. */
export function gatewayCatalogRequest(provider: Provider) {
    const { type, apiKey } = provider;
    const custom = provider.customHeaders ? JSON.parse(provider.customHeaders) : {};
    if (type === 'openrouter') {
        const { url, headers } = linkedOpenRouterModelsRequest(provider);
        return { urls: [url], headers: { ...headers, 'Content-Type': 'application/json', ...custom } as Record<string, string> };
    }
    const base = catalogBase(provider.baseURL || (type === 'openai' ? 'https://api.openai.com/v1' : ''));
    const urls = [`${base}/models`];
    if (type === 'custom' && !/\/v\d+[a-z]*$/i.test(base)) urls.push(`${base}/v1/models`);
    const headers: Record<string, string> =
        type === 'custom' && provider.apiFormat === 'anthropic'
            ? { 'x-api-key': apiKey, 'anthropic-version': '2023-06-01' }
            : { Authorization: `Bearer ${apiKey}` };
    return { urls, headers: { ...headers, 'Content-Type': 'application/json', ...gatewayListHeaders(provider), ...custom } as Record<string, string> };
}

export function zaiCodingBase(base?: string | null) {
    return catalogBase(base || 'https://api.z.ai/api/coding/paas/v4');
}

export function catalogProtocol(provider: Provider) {
    if (provider.type === 'cloudflare-ai-gateway') {
        const url = provider.baseURL?.toLowerCase();
        if (url?.includes('/anthropic')) return 'anthropic';
        if (url?.includes('/google')) return 'google';
    }
    return provider.type === 'custom' && provider.apiFormat === 'anthropic' ? 'anthropic' : provider.type;
}

/** The agent cannot choose a default host for a third party's credentials. Unknown links have no HTTP destination. */
export function linkedCatalogRequest(cmd: string, provider: Provider) {
    const keys = splitApiKeys(provider.apiKey);
    if (!provider.enabled || !keys.length || !['codex-acp', 'claude-code-acp'].includes(cmd)) return;
    if (keys.length > 1 && catalogProtocol(provider) !== 'anthropic') return;
    const base = provider.baseURL ? catalogBase(provider.baseURL) : undefined;
    const headers: Record<string, string> = { Authorization: `Bearer ${provider.apiKey}`, 'Content-Type': 'application/json' };
    let endpoint: string;
    switch (provider.type) {
        case 'custom':
            if (!base) return;
            return gatewayCatalogRequest(provider);
        case 'openai':
        case 'openrouter':
            return gatewayCatalogRequest(provider);
        case 'anthropic': {
            if (cmd !== 'claude-code-acp') return;
            const root = base || 'https://api.anthropic.com';
            endpoint = root.endsWith('/v1') ? root : `${root}/v1`;
            delete headers.Authorization;
            headers['x-api-key'] = provider.apiKey;
            headers['anthropic-version'] = '2023-06-01';
            break;
        }
        case 'zai-coding-plan':
            if (cmd !== 'claude-code-acp') return;
            endpoint = zaiCodingBase(base);
            break;
        case 'kimi-coding-plan':
            if (cmd !== 'claude-code-acp') return;
            endpoint = base || 'https://api.kimi.com/coding/v1';
            break;
        case 'moonshot':
            endpoint = base || 'https://api.moonshot.cn/v1';
            break;
        case 'deepseek':
            endpoint = base || 'https://api.deepseek.com';
            break;
        case 'volcengine':
            endpoint = base || 'https://ark.cn-beijing.volces.com/api/v3';
            break;
        case 'aihubmix':
            endpoint = resolveAihubmixOpenAIBaseURL(base);
            headers['APP-Code'] = 'OJQA1051';
            break;
        default:
            return;
    }
    return { urls: [`${endpoint}/models`], headers };
}

/** Try the conventional custom /v1 path only on HTTP failure, never to hide a partial response. */
async function requestList(fetcher: typeof fetch, protocol: string, { urls, headers }: ReturnType<typeof gatewayCatalogRequest>) {
    for (const url of urls) {
        const response = await fetchCatalogList(fetcher, protocol, url, headers);
        if (response.ok) return { url, response };
        await response.body?.cancel();
        if (url === urls.at(-1)) throw new Error(`HTTP ${response.status}: ${response.statusText}`);
    }
    throw new Error('No catalog URL');
}

export async function fetchLinkedCatalog(cmd: string, provider: Provider, fetcher: typeof fetch, background: boolean) {
    const keys = splitApiKeys(provider.apiKey);
    // Anthropic already handles all keys as one bounded, all-or-nothing paginated list.
    if (catalogProtocol(provider) === 'anthropic' || keys.length < 2) {
        const models = await fetchLinkedKey(cmd, keys.length === 1 ? { ...provider, apiKey: keys[0] } : provider, fetcher);
        return models && { models, partial: false };
    }
    if (background) return;
    const models = [];
    let partial = false;
    for (const apiKey of keys) {
        try {
            const list = await fetchLinkedKey(cmd, { ...provider, apiKey }, fetcher);
            if (!list) return;
            models.push(...list);
        } catch {
            partial = true;
        }
    }
    return models.length ? { models, partial } : undefined;
}

/** A linked agent projects a provider response into its own schema, not the direct provider's stored rows. */
async function fetchLinkedKey(cmd: string, provider: Provider, fetcher: typeof fetch) {
    const request = linkedCatalogRequest(cmd, provider);
    if (!request) return;
    const { response } = await requestList(fetcher, catalogProtocol(provider), request);
    const body = await readCatalog(response);
    const items = body.data ?? body.models;
    if (!Array.isArray(items) || !items.length) throw new Error('Empty linked catalog');
    return items.map(item => {
        const id = item?.id || item?.name;
        if (typeof id !== 'string' || !id.trim()) throw new Error('Invalid linked model');
        const claude = cmd === 'claude-code-acp';
        return {
            id,
            name: claude ? gatewayModelName(item, id) : id,
            capabilities: { ...(claude ? { vision: !!item.id?.includes('vision') } : {}), streaming: true, functionCalling: true },
        };
    });
}

/** The target's entire catalog participates in CAS. A linked source's own catalog is not an input to HTTP discovery. */
export function catalogRevision(provider: Provider | undefined, linked?: Provider) {
    return JSON.stringify([provider, linked && { ...linked, availableModels: undefined }]);
}

/** Enumerate IDs only: decoding one damaged JSON column here would suppress all healthy siblings. */
export function enabledCatalogIds(db: DatabaseService) {
    return (db.getSqlite()?.prepare('SELECT id FROM providers WHERE enabled = 1').all() ?? []) as Array<{ id: string }>;
}
