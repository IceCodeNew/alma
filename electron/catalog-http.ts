import { hasGatewayModelId } from './gateway-model-hints';
import { PartialModelList, splitApiKeys } from './multi-key-fetch';
import { networkFetch } from './network';

const catalogByteLimit = 64 * 1024 * 1024;
const maxCatalogPages = 100;

async function catalogBytes(response: Response, remaining: number) {
    const reader = response.body?.getReader();
    if (!reader) throw new Error('Empty or malformed model catalog');
    const chunks: Uint8Array[] = [];
    for (;;) {
        const { done, value } = await reader.read();
        if (done) return Buffer.concat(chunks);
        if ((remaining -= value.byteLength) < 0) {
            await reader.cancel();
            throw new Error('Catalog too large');
        }
        chunks.push(value);
    }
}

// Reject URL credentials even on the first hop.
export const isCatalogDestination = (url: URL, origin: string): boolean =>
    (url.protocol === 'https:' || url.protocol === 'http:') && url.origin === origin && url.href.startsWith(`${origin}/`);

async function requestCatalog(url: URL, init: RequestInit): Promise<Response> {
    const { origin } = url;
    for (let hop = 0; ; hop++) {
        init.signal?.throwIfAborted();
        const response = await networkFetch(url.href, { ...init, redirect: 'manual' });
        if (response instanceof PartialModelList) return new Response(response.body, { status: 206, headers: response.headers });
        const location = [301, 302, 303, 307, 308].includes(response.status) ? response.headers.get('location') : null;
        if (!location) return response;
        await response.body?.cancel();
        url = new URL(location, url);
        if (hop >= 20 || !isCatalogDestination(url, origin)) throw new Error('Unsafe catalog redirect');
    }
}

export type CatalogResponses = Map<string, Promise<() => Response>>;

// Share only buffered GET bytes within one pass, never parsed models or write decisions.
export function createCatalogFetch(signal?: AbortSignal, responses?: CatalogResponses): typeof fetch {
    return async (input, init = {}) => {
        if (input instanceof Request || init.body || (init.method && init.method !== 'GET')) throw new Error('Expected a catalog GET');
        const url = new URL(input.toString());
        if (!isCatalogDestination(url, url.origin)) throw new Error('Invalid catalog URL');
        if (!responses || !signal) return requestCatalog(url, signal ? { ...init, signal } : init);
        signal.throwIfAborted();
        const key = JSON.stringify([url.href, [...new Headers(init.headers)]]);
        let pending = responses.get(key);
        if (!pending) {
            pending = requestCatalog(url, { ...init, signal }).then(async response => {
                const body = response.body ? await catalogBytes(response, catalogByteLimit) : null;
                return () => new Response(body, response);
            });
            responses.set(key, pending);
        }
        const replay = await pending;
        signal.throwIfAborted();
        return replay();
    };
}

export class IncompleteCatalog extends Error {
    override message = 'Incomplete model catalog';
}

function pageCursor(google: boolean, body: Record<string, unknown>): string {
    if (google ? body.has_more : body.nextPageToken) throw new IncompleteCatalog();
    if (google ? body.nextPageToken == null || body.nextPageToken === '' : body.has_more == null || body.has_more === false) return '';
    const cursor = google ? body.nextPageToken : body.has_more === true ? body.last_id : undefined;
    if (typeof cursor === 'string' && cursor.trim()) return cursor;
    throw new IncompleteCatalog();
}

// Split keys before networkFetch can merge first pages; only query cursor values come from the server.
export async function fetchCatalogList(fetcher: typeof fetch, protocol: string, endpoint: string, headers: Record<string, string>) {
    if (protocol !== 'google' && protocol !== 'anthropic') return fetcher(endpoint, { headers });
    const google = protocol === 'google';
    const [header, field, param] = google ? ['x-goog-api-key', 'models', 'pageToken'] : ['x-api-key', 'data', 'after_id'];
    const keys = splitApiKeys(headers[header] ?? new URL(endpoint).searchParams.get('key'));
    const all: unknown[] = [];
    let remaining = catalogByteLimit;
    for (const key of keys.length ? keys : ['']) {
        const url = new URL(endpoint);
        if (google) url.searchParams.set('key', key);
        const auth = header in headers ? { ...headers, [header]: key } : headers;
        const seen = new Set<string>();
        for (;;) {
            const response = await fetcher(url.href, { headers: auth }).catch(error => {
                if (all.length || keys.length > 1) throw new IncompleteCatalog();
                throw error;
            });
            if (!response.ok && !all.length) return response;
            if (!response.ok || response.status === 206) {
                await response.body?.cancel();
                throw new IncompleteCatalog();
            }
            let bytes, body;
            try {
                bytes = await catalogBytes(response, remaining);
                remaining -= bytes.byteLength;
                body = JSON.parse(new TextDecoder().decode(bytes));
            } catch {
                throw new IncompleteCatalog();
            }
            const items = body?.[field];
            if (!Array.isArray(items) || !items.length) throw new IncompleteCatalog();
            const cursor = pageCursor(google, body);
            if (!cursor && !seen.size && keys.length <= 1) return new Response(bytes);
            for (const item of items) {
                const id = google ? item?.name : item?.id;
                if (typeof id !== 'string' || !(google ? id.replace(/^models\//, '') : id).trim()) throw new IncompleteCatalog();
                all.push(item);
            }
            if (!cursor) break;
            if (seen.has(cursor) || seen.size + 1 >= maxCatalogPages || Buffer.byteLength(cursor) > 8192) throw new IncompleteCatalog();
            seen.add(cursor);
            url.searchParams.set(param, cursor);
        }
    }
    return Response.json({ [field]: all });
}

export async function readCatalog(response: Response) {
    if (response.status === 206) {
        await response.body?.cancel();
        throw new IncompleteCatalog();
    }
    const data = await response.json();
    if (data?.has_more || data?.nextPageToken) throw new IncompleteCatalog();
    return data;
}

export async function readCatalogItems(response: Response): Promise<Array<{ id: string }>> {
    const { data } = await readCatalog(response);
    if (!Array.isArray(data) || !data.length || !data.every(hasGatewayModelId)) throw new Error('Empty or malformed model catalog');
    return data;
}
