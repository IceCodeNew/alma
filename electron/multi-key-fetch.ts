/**
 * Several API keys in one provider's key field (yetone/alma-releases#894,
 * Discord: vito wang): `sk-a,sk-b,sk-c` (commas or new lines) is an ordered
 * list. A gateway that issues one key per model family answers a key that
 * does not cover a model with 401/403 (or "no available channel"), so trying
 * the keys in order finds the one that does, and the model → key hit is
 * remembered so later requests go straight to it.
 *
 * This works at the fetch layer: a request whose auth header (Authorization
 * Bearer, x-api-key, x-goog-api-key, api-key) or `key=` query holds a list is
 * sent with one key at a time. The next key is tried only when the answer
 * says the key does not fit (401, 403, 429, or a 4xx/5xx whose body names a
 * key or channel problem), and only before any of the body is used, so a
 * streamed reply is never repeated. A request whose body cannot be sent
 * twice goes out with the first key it would try.
 *
 * A model list (GET …/models) is asked of every key and the lists merged, so
 * Settings → Fetch shows the models of all of them.
 */

const KEY_HEADERS = ['authorization', 'x-api-key', 'x-goog-api-key', 'api-key'];
const HIT_TTL_MS = 7 * 24 * 60 * 60 * 1000;
const HIT_CAP = 2000;

/** The keys a key field holds, in order (blanks and repeats dropped). */
export function splitApiKeys(value: string | null | undefined): string[] {
    if (!value) return [];
    const out: string[] = [];
    for (const part of value.split(/[,\n\r]+/)) {
        const k = part.trim();
        if (k && !out.includes(k)) out.push(k);
    }
    return out;
}

/** Whether a key field holds more than one key. */
export function hasMultipleApiKeys(value: string | null | undefined): boolean {
    return splitApiKeys(value).length > 1;
}

/** The first key of a key field: what a caller that cannot rotate sends. */
export function primaryApiKey(value: string | null | undefined): string {
    return splitApiKeys(value)[0] ?? (value ?? '');
}

type Slot = { kind: 'header'; name: string; prefix: string; keys: string[] } | { kind: 'query'; keys: string[] };

function findSlot(headers: Headers, url: URL | null): Slot | null {
    for (const name of KEY_HEADERS) {
        const v = headers.get(name);
        if (!v || !/[,\n\r]/.test(v)) continue;
        const prefix = name === 'authorization' ? (/^\s*Bearer\s+/i.exec(v)?.[0] ?? '') : '';
        if (name === 'authorization' && !prefix) continue;
        const keys = splitApiKeys(v.slice(prefix.length));
        if (keys.length > 1) return { kind: 'header', name, prefix, keys };
    }
    const q = url?.searchParams.get('key');
    if (q && /[,\n\r]/.test(q)) {
        const keys = splitApiKeys(q);
        if (keys.length > 1) return { kind: 'query', keys };
    }
    return null;
}

const KEY_PROBLEM =
    /no available channel|无可用渠道|没有可用|model[^.\n]{0,40}not (supported|found|available|allowed|exist)|not (allowed|authori[sz]ed|permitted) to (use|access)|does not have access|no access to|access to (this |the )?model|invalid[^.\n]{0,20}(api[ _-]?key|token)|incorrect api key|unauthori[sz]ed|permission denied|insufficient[^.\n]{0,20}(quota|balance|credit)|quota exceeded|exceeded your current quota|rate limit|额度|余额不足|无权|令牌|分组/i;

/** Whether an answer says the key does not fit, so the next one may. */
export async function keyDoesNotFit(response: Response): Promise<boolean> {
    const s = response.status;
    if (s === 401 || s === 403 || s === 429) return true;
    if (s < 400 || s === 408) return false;
    let text = '';
    try {
        text = (await response.clone().text()).slice(0, 4000);
    } catch {
        return false;
    }
    return KEY_PROBLEM.test(text);
}

function replayable(body: unknown): boolean {
    return (
        body === undefined ||
        body === null ||
        typeof body === 'string' ||
        body instanceof URLSearchParams ||
        body instanceof ArrayBuffer ||
        ArrayBuffer.isView(body) ||
        (typeof Blob !== 'undefined' && body instanceof Blob)
    );
}

function modelOf(body: unknown): string | null {
    if (typeof body !== 'string' || !body.includes('"model"')) return null;
    try {
        const m = (JSON.parse(body) as { model?: unknown }).model;
        return typeof m === 'string' ? m : null;
    } catch {
        return null;
    }
}

function fingerprint(keys: string[]): string {
    // Not a secret store: a short digest so the cache never holds a key.
    let h = 0x811c9dc5;
    for (const ch of keys.join('\n')) {
        h ^= ch.codePointAt(0)!;
        h = Math.imul(h, 0x01000193) >>> 0;
    }
    return `${keys.length}:${h.toString(36)}`;
}

const hits = new Map<string, { index: number; at: number }>();

function hitFor(id: string, count: number): number | null {
    const h = hits.get(id);
    if (!h) return null;
    if (Date.now() - h.at > HIT_TTL_MS || h.index >= count) {
        hits.delete(id);
        return null;
    }
    return h.index;
}

function remember(id: string, index: number): void {
    hits.delete(id);
    hits.set(id, { index, at: Date.now() });
    if (hits.size > HIT_CAP) hits.delete(hits.keys().next().value!);
}

/** Forget every remembered hit (tests). */
export function clearKeyHits(): void {
    hits.clear();
}

function flatHeaders(h: RequestInit['headers']): [string, string][] | null {
    if (!h || h instanceof Headers) return null;
    const pairs = Array.isArray(h) ? h : Object.entries(h);
    if (!pairs.some(([, v]) => typeof v === 'string' && /[\r\n]/.test(v))) return null;
    return pairs.map(([k, v]) => [k, typeof v === 'string' ? v.trim().replace(/\s*[\r\n]+\s*/g, ',') : String(v)]);
}

type ListBody = Record<string, unknown>;

function listItemId(item: unknown): string | null {
    if (!item || typeof item !== 'object') return null;
    const o = item as { id?: unknown; name?: unknown };
    return typeof o.id === 'string' ? o.id : typeof o.name === 'string' ? o.name : null;
}

/** Merges model-list bodies: OpenAI/Anthropic `data`, Gemini/Ollama `models`. */
export function mergeModelLists(bodies: ListBody[]): ListBody {
    const out: ListBody = { ...bodies[0] };
    for (const field of ['data', 'models']) {
        if (!bodies.some(b => Array.isArray(b[field]))) continue;
        const seen = new Set<string>();
        const merged: unknown[] = [];
        for (const b of bodies) {
            const arr = b[field];
            if (!Array.isArray(arr)) continue;
            for (const item of arr) {
                const id = listItemId(item);
                if (id !== null) {
                    if (seen.has(id)) continue;
                    seen.add(id);
                }
                merged.push(item);
            }
        }
        out[field] = merged;
    }
    // One merged page: a later key's cursor would skip the others' models.
    delete out.nextPageToken;
    delete out.has_more;
    delete out.last_id;
    return out;
}

function isModelList(url: URL | null, init: RequestInit): boolean {
    const method = (init.method ?? 'GET').toUpperCase();
    return method === 'GET' && !!url && /\/models\/?$/.test(url.pathname);
}

/** Ordinary callers can use a partial union. A catalog writer must never persist it. */
export class PartialModelList extends Response {}

/** Wraps a fetch so a request carrying several keys tries them in turn. */
export function withMultiKeyRotation(inner: typeof fetch): typeof fetch {
    return async (input, init = {}) => {
        if (typeof input !== 'string' && !(input instanceof URL)) return inner(input, init);
        let url: URL | null = null;
        try {
            url = new URL(String(input));
        } catch {
            url = null;
        }
        let headers: Headers;
        try {
            headers = new Headers(init.headers ?? undefined);
        } catch (e) {
            // A key field saved one key per line puts new lines in the header,
            // which Headers refuses: read them as the commas they stand for.
            const flat = flatHeaders(init.headers);
            if (!flat) throw e;
            headers = new Headers(flat);
        }
        const slot = findSlot(headers, url);
        if (!slot) return inner(input, init);

        const id = `${fingerprint(slot.keys)}|${url?.host ?? ''}|${modelOf(init.body) ?? url?.pathname ?? ''}`;
        const hit = hitFor(id, slot.keys.length);
        const order = slot.keys.map((_, i) => i);
        if (hit !== null) order.unshift(...order.splice(hit, 1));
        const tries = replayable(init.body) ? order : order.slice(0, 1);
        const send = (index: number) => {
            const key = slot.keys[index];
            const h = new Headers(headers);
            let target: string | URL = input;
            if (slot.kind === 'header') h.set(slot.name, slot.prefix + key);
            // Gemini sends the key both as x-goog-api-key and ?key=.
            const q = url?.searchParams.get('key');
            if (url && q && splitApiKeys(q).length > 1) {
                const u = new URL(url);
                u.searchParams.set('key', key);
                target = u.toString();
            }
            return inner(target, { ...init, headers: h });
        };

        if (isModelList(url, init)) {
            const answers = await Promise.all(slot.keys.map((_, i) => send(i).catch((e: unknown) => e)));
            const bodies: ListBody[] = [];
            let first: Response | null = null;
            for (const a of answers) {
                if (!(a instanceof Response)) continue;
                if (a.ok) {
                    try {
                        const b = (await a.clone().json()) as unknown;
                        if (b && typeof b === 'object' && !Array.isArray(b)) {
                            first ??= a;
                            bodies.push(b as ListBody);
                            continue;
                        }
                    } catch {
                        /* not JSON: not a list this can merge */
                    }
                }
                if (a.ok) first ??= a;
            }
            if (first && bodies.length > 0) {
                const h = new Headers(first.headers);
                h.delete('content-length');
                h.delete('content-encoding');
                h.set('content-type', 'application/json');
                // Merging discards per-key cursors. A catalog consumer must still know when a key returned only a page.
                const partial =
                    bodies.length !== answers.length ||
                    answers.some(a => a instanceof Response && a.status === 206) ||
                    bodies.some(b => b.has_more || b.nextPageToken);
                const ListResponse = partial ? PartialModelList : Response;
                return new ListResponse(JSON.stringify(mergeModelLists(bodies)), { status: 200, statusText: first.statusText, headers: h });
            }
            if (first) return first;
            const r = answers.find((a): a is Response => a instanceof Response);
            if (r) return r;
            throw answers[0];
        }

        for (let n = 0; n < tries.length; n++) {
            const index = tries[n];
            const response = await send(index);
            const last = n === tries.length - 1;
            if (response.ok) {
                remember(id, index);
                return response;
            }
            if (last || !(await keyDoesNotFit(response))) return response;
            if (hit === index) hits.delete(id);
            await response.body?.cancel().catch(() => undefined);
        }
        // Unreachable: the last try always returns.
        return inner(input, init);
    };
}
