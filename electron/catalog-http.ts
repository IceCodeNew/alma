import { networkFetch } from './network';
import { hasGatewayModelId } from './gateway-model-hints';
import { PartialModelList, splitApiKeys } from './multi-key-fetch';

const catalogByteLimit = 64 * 1024 * 1024;
const maxCatalogPages = 100;

// Count decoded bytes, including chunked and compressed responses.
async function catalogBytes(response: Response, remaining: number) {
    const reader = response.body?.getReader();
    if (!reader) throw new Error('Empty or malformed model catalog');
    const chunks: Uint8Array[] = [];
    for (;;) {
        const { done, value } = await reader.read();
        if (done) return Buffer.concat(chunks);
        remaining -= value.byteLength;
        if (remaining < 0) {
            await reader.cancel();
            throw new Error('Catalog too large');
        }
        chunks.push(value);
    }
}

/** Origin includes scheme and effective port, but not URL credentials. Reject those even on the first hop. */
export function isCatalogDestination(url: URL, origin: string): boolean {
    return (url.protocol === 'https:' || url.protocol === 'http:') && url.origin === origin && url.href.startsWith(`${origin}/`);
}

/** Catalog credentials can appear in arbitrary headers or the query. Check each hop before sending anything. */
async function requestCatalog(url: URL, init: RequestInit): Promise<Response> {
    const origin = url.origin;
    for (let hop = 0; ; hop++) {
        init.signal?.throwIfAborted();
        const response = await networkFetch(url.href, { ...init, redirect: 'manual' });
        if (response instanceof PartialModelList) return new Response(response.body, { status: 206, headers: response.headers });
        if (![301, 302, 303, 307, 308].includes(response.status)) return response;
        const location = response.headers.get('location');
        if (!location) return response;
        await response.body?.cancel();
        url = new URL(location, url);
        if (hop >= 20 || !isCatalogDestination(url, origin)) throw new Error('Unsafe catalog redirect');
    }
}

export type CatalogResponses = Map<string, Promise<() => Response>>;

/** A pass shares only GET bytes, never a provider's parsed models or write decision. Keys stay local to this pass. */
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
                // Buffer once: cloning a live stream leaves a slow or abandoned tee when the owner stops.
                if (!response.body) return () => new Response(null, response);
                const body = await catalogBytes(response, catalogByteLimit);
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
    constructor() {
        super('Incomplete model catalog');
    }
}

function pageCursor(google: boolean, body: Record<string, unknown>): string {
    if (google) {
        if (body.has_more) throw new IncompleteCatalog();
        if (body.nextPageToken == null || body.nextPageToken === '') return '';
        if (typeof body.nextPageToken === 'string' && body.nextPageToken.trim()) return body.nextPageToken;
    } else {
        if (body.nextPageToken) throw new IncompleteCatalog();
        if (body.has_more == null || body.has_more === false) return '';
        if (body.has_more === true && typeof body.last_id === 'string' && body.last_id.trim()) return body.last_id;
    }
    throw new IncompleteCatalog();
}

/** Split before networkFetch can merge first pages. Only a query value comes from the server, never a URL. */
export async function fetchCatalogList(fetcher: typeof fetch, protocol: string, endpoint: string, headers: Record<string, string>) {
    if (protocol !== 'google' && protocol !== 'anthropic') return fetcher(endpoint, { headers });
    const google = protocol === 'google';
    const header = google ? 'x-goog-api-key' : 'x-api-key';
    const field = google ? 'models' : 'data';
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
                // After the first page a linked agent must not fall back to CLI discovery.
                if (all.length || keys.length > 1) throw new IncompleteCatalog();
                throw error;
            });
            // An initial HTTP failure can still select a custom gateway's /v1 path.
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
            url.searchParams.set(google ? 'pageToken' : 'after_id', cursor);
        }
    }
    return Response.json({ [field]: all });
}

/** Check the envelope before any provider-specific mapping can discard pagination evidence. */
export async function readCatalog(response: Response) {
    if (response.status === 206) {
        await response.body?.cancel();
        throw new IncompleteCatalog();
    }
    const data = await response.json();
    if (data?.has_more || data?.nextPageToken) throw new IncompleteCatalog();
    return data;
}

/** Reject the whole page rather than silently filtering damaged rows and deleting their settings. */
export async function readCatalogItems(response: Response): Promise<Array<{ id: string }>> {
    const { data } = await readCatalog(response);
    if (!Array.isArray(data) || !data.length || !data.every(hasGatewayModelId)) {
        throw new Error('Empty or malformed model catalog');
    }
    return data;
}
