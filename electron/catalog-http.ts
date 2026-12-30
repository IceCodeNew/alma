import { networkFetch } from './network';
import { hasGatewayModelId } from './gateway-model-hints';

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
                const reader = response.body.getReader();
                const chunks: Uint8Array[] = [];
                let bytes = 0;
                for (;;) {
                    const { done, value } = await reader.read();
                    if (done) break;
                    bytes += value.byteLength;
                    // Match the Go decoded body limit, including chunked and compressed responses.
                    if (bytes > 64 * 1024 * 1024) {
                        await reader.cancel();
                        throw new Error('Catalog too large');
                    }
                    chunks.push(value);
                }
                const body = Buffer.concat(chunks);
                return () => new Response(body, response);
            });
            responses.set(key, pending);
        }
        const replay = await pending;
        signal.throwIfAborted();
        return replay();
    };
}

/** Check the envelope before any provider-specific mapping can discard pagination evidence. */
export async function readCatalog(response: Response) {
    if (response.status === 206) {
        await response.body?.cancel();
        throw new Error('Incomplete model catalog');
    }
    const data = await response.json();
    if (data?.has_more || data?.nextPageToken) throw new Error('Incomplete model catalog');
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
