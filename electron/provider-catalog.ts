import { resolveAihubmixOpenAIBaseURL } from '../shared/lib/aihubmix';
import { fetchCatalogList, readCatalog } from './catalog-http';
import type { Provider } from './database-schema';
import type { DatabaseService } from './database-sqlite';
import { gatewayListHeaders, gatewayModelName } from './gateway-model-hints';
import { splitApiKeys } from './multi-key-fetch';
import { linkedOpenRouterModelsRequest } from './openrouter-images';

const ZAI_CODING_DEFAULT = 'https://api.z.ai/api/coding/paas/v4';
const LINKED_BASES: Record<string, { url: string; claudeOnly?: boolean }> = {
    'zai-coding-plan': { url: ZAI_CODING_DEFAULT, claudeOnly: true },
    'kimi-coding-plan': { url: 'https://api.kimi.com/coding/v1', claudeOnly: true },
    moonshot: { url: 'https://api.moonshot.cn/v1' },
    deepseek: { url: 'https://api.deepseek.com' },
    volcengine: { url: 'https://ark.cn-beijing.volces.com/api/v3' },
};

// Validate before joining: appending a path to a bare scheme can turn the path into a hostname.
function catalogBase(value: string): string {
    const base = value.trim().replace(/\/+$/, '');
    if (!/^https?:\/\//i.test(base)) throw new Error('the Base URL must start with http:// or https:// — check that the API key was not pasted into it');
    new URL(base);
    return base;
}

export const zaiCodingBase = (base?: string | null) => catalogBase(base || ZAI_CODING_DEFAULT);

export function gatewayCatalogRequest(provider: Provider) {
    const { type, apiKey } = provider;
    const custom = provider.customHeaders ? JSON.parse(provider.customHeaders) : {};
    if (type === 'openrouter') {
        const { url, headers } = linkedOpenRouterModelsRequest(provider);
        return { urls: [url], headers: { ...headers, 'Content-Type': 'application/json', ...custom } as Record<string, string> };
    }
    const base = catalogBase(provider.baseURL || (type === 'openai' ? 'https://api.openai.com/v1' : ''));
    const urls = [`${base}/models`, ...(type === 'custom' && !/\/v\d+[a-z]*$/i.test(base) ? [`${base}/v1/models`] : [])];
    const auth =
        type === 'custom' && provider.apiFormat === 'anthropic'
            ? { 'x-api-key': apiKey, 'anthropic-version': '2023-06-01' }
            : { Authorization: `Bearer ${apiKey}` };
    return { urls, headers: { ...auth, 'Content-Type': 'application/json', ...gatewayListHeaders(provider), ...custom } as Record<string, string> };
}

export function catalogProtocol(provider: Provider) {
    if (provider.type === 'cloudflare-ai-gateway') {
        const url = provider.baseURL?.toLowerCase();
        if (url?.includes('/anthropic')) return 'anthropic';
        if (url?.includes('/google')) return 'google';
    }
    return provider.type === 'custom' && provider.apiFormat === 'anthropic' ? 'anthropic' : provider.type;
}

// Resolve destinations by provider, never by agent; unknown links have no trusted HTTP host.
export function linkedCatalogRequest(cmd: string, provider: Provider) {
    const keys = splitApiKeys(provider.apiKey);
    if (!provider.enabled || !keys.length || !['codex-acp', 'claude-code-acp'].includes(cmd)) return;
    if (keys.length > 1 && catalogProtocol(provider) !== 'anthropic') return;
    const base = provider.baseURL ? catalogBase(provider.baseURL) : undefined;
    if (provider.type === 'custom' || provider.type === 'openai' || provider.type === 'openrouter') {
        return provider.type === 'custom' && !base ? undefined : gatewayCatalogRequest(provider);
    }
    const headers: Record<string, string> = { Authorization: `Bearer ${provider.apiKey}`, 'Content-Type': 'application/json' };
    if (provider.type === 'anthropic') {
        if (cmd !== 'claude-code-acp') return;
        const root = base || 'https://api.anthropic.com';
        return {
            urls: [`${root.endsWith('/v1') ? root : `${root}/v1`}/models`],
            headers: { 'x-api-key': provider.apiKey, 'anthropic-version': '2023-06-01', 'Content-Type': 'application/json' },
        };
    }
    if (provider.type === 'aihubmix') return { urls: [`${resolveAihubmixOpenAIBaseURL(base)}/models`], headers: { ...headers, 'APP-Code': 'OJQA1051' } };
    const spec = LINKED_BASES[provider.type];
    if (!spec || (spec.claudeOnly && cmd !== 'claude-code-acp')) return;
    return { urls: [`${base || spec.url}/models`], headers };
}

async function fetchLinkedKey(cmd: string, provider: Provider, fetcher: typeof fetch) {
    const request = linkedCatalogRequest(cmd, provider);
    if (!request) return;
    let response: Response | undefined;
    for (const url of request.urls) {
        response = await fetchCatalogList(fetcher, catalogProtocol(provider), url, request.headers);
        if (response.ok) break;
        await response.body?.cancel();
        if (url === request.urls.at(-1)) throw new Error(`HTTP ${response.status}: ${response.statusText}`);
    }
    const body = await readCatalog(response!);
    const items = body.data ?? body.models;
    if (!Array.isArray(items) || !items.length) throw new Error('Empty linked catalog');
    const claude = cmd === 'claude-code-acp';
    return items.map(item => {
        const id = item?.id || item?.name;
        if (typeof id !== 'string' || !id.trim()) throw new Error('Invalid linked model');
        return {
            id,
            name: claude ? gatewayModelName(item, id) : id,
            capabilities: { ...(claude ? { vision: !!item.id?.includes('vision') } : {}), streaming: true, functionCalling: true },
        };
    });
}

export async function fetchLinkedCatalog(cmd: string, provider: Provider, fetcher: typeof fetch, background: boolean) {
    const keys = splitApiKeys(provider.apiKey);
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

// Target catalog participates in CAS; a linked source's own catalog does not affect HTTP discovery.
export const catalogRevision = (provider: Provider | undefined, linked?: Provider) =>
    JSON.stringify([provider, linked && { ...linked, availableModels: undefined }]);

// Enumerate IDs only so one damaged JSON column cannot suppress healthy siblings.
export const enabledCatalogIds = (db: DatabaseService) =>
    (db.getSqlite()?.prepare('SELECT id FROM providers WHERE enabled = 1').all() ?? []) as Array<{ id: string }>;
