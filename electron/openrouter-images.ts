import type { ModelCapabilities } from './model-capabilities';

export interface OpenRouterCatalogModel {
    id: string;
    name?: string;
    context_length?: number;
    architecture?: {
        modality?: string;
        input_modalities?: string[];
        output_modalities?: string[];
    };
}

export interface OpenRouterImageGenerationResponse {
    data?: Array<{
        b64_json?: string;
        media_type?: string;
    }>;
}

type FetchLike = (input: string, init?: RequestInit) => Promise<Response>;

export function openRouterCatalogBase(baseURL?: string | null): string {
    if (baseURL == null || baseURL === '') return 'https://openrouter.ai/api/v1';
    // Validate the base first: appending /models to a bare scheme can turn "models" into the host.
    const url = new URL(baseURL);
    if (url.protocol !== 'https:' && url.protocol !== 'http:') throw new Error('OpenRouter requires an HTTP or HTTPS base URL');
    return baseURL.replace(/\/+$/, '');
}

export function linkedOpenRouterModelsRequest(provider: { baseURL?: string | null; apiKey: string }) {
    return {
        url: `${openRouterCatalogBase(provider.baseURL)}/models`,
        headers: { Authorization: `Bearer ${provider.apiKey}` },
    };
}

function unique(values: Array<string | undefined>): string[] | undefined {
    const merged = [...new Set(values.filter((value): value is string => Boolean(value)))];
    return merged.length > 0 ? merged : undefined;
}

/** Merge OpenRouter's chat and image catalogs without losing modality metadata. */
export function mergeOpenRouterModelCatalogs(...catalogs: OpenRouterCatalogModel[][]): OpenRouterCatalogModel[] {
    const byId = new Map<string, OpenRouterCatalogModel>();

    for (const catalog of catalogs) {
        for (const model of catalog) {
            if (!model?.id) continue;
            const previous = byId.get(model.id);
            if (!previous) {
                byId.set(model.id, model);
                continue;
            }

            byId.set(model.id, {
                ...previous,
                ...model,
                name: model.name || previous.name,
                context_length: model.context_length ?? previous.context_length,
                architecture: {
                    ...previous.architecture,
                    ...model.architecture,
                    modality: model.architecture?.modality || previous.architecture?.modality,
                    input_modalities: unique([...(previous.architecture?.input_modalities || []), ...(model.architecture?.input_modalities || [])]),
                    output_modalities: unique([...(previous.architecture?.output_modalities || []), ...(model.architecture?.output_modalities || [])]),
                },
            });
        }
    }

    return [...byId.values()];
}

export function getOpenRouterApiCapabilities(model: OpenRouterCatalogModel): Partial<ModelCapabilities> {
    return {
        ...(model.context_length ? { contextWindow: model.context_length } : {}),
        ...(model.architecture?.input_modalities?.includes('image') ? { vision: true } : {}),
        ...(model.architecture?.output_modalities?.includes('image') ? { imageOutput: true } : {}),
    };
}

/**
 * OpenRouter publishes chat-capable models and dedicated image models through
 * separate catalogs. Either endpoint may be unavailable on compatible proxies,
 * so one successful catalog is enough.
 */
export async function fetchOpenRouterModelCatalog(
    fetcher: FetchLike,
    baseURL: string | null | undefined,
    headers: Record<string, string>,
    requireComplete = false
): Promise<{ models: OpenRouterCatalogModel[]; warnings: string[] }> {
    const normalizedBaseURL = openRouterCatalogBase(baseURL);
    const endpoints = ['/models', '/images/models'];
    const results = await Promise.allSettled(
        endpoints.map(async endpoint => {
            const response = await fetcher(`${normalizedBaseURL}${endpoint}`, { headers });
            if (!response.ok) {
                throw new Error(`${endpoint}: HTTP ${response.status} ${response.statusText}`.trim());
            }
            const body = (await response.json()) as { data?: OpenRouterCatalogModel[]; has_more?: boolean; nextPageToken?: string };
            const models = Array.isArray(body.data) ? body.data : [];
            // Manual Fetch can preview a partial catalog, but its caller must know not to store it.
            const incomplete =
                response.status === 206 || body.has_more || body.nextPageToken || !models.length || models.some(m => typeof m?.id !== 'string' || !m.id.trim());
            return { models, incomplete };
        })
    );

    const catalogs: OpenRouterCatalogModel[][] = [];
    const warnings: string[] = [];
    results.forEach((result, index) => {
        if (result.status === 'fulfilled') {
            if (result.value.incomplete) warnings.push(`${endpoints[index]}: incomplete catalog`);
            catalogs.push(result.value.models);
        } else {
            const reason = result.reason instanceof Error ? result.reason.message : String(result.reason);
            warnings.push(`${endpoints[index]} failed: ${reason}`);
        }
    });

    if (catalogs.length === 0 || (requireComplete && warnings.length)) {
        throw new Error(warnings.join('; ') || 'OpenRouter model catalogs returned no response');
    }

    return { models: mergeOpenRouterModelCatalogs(...catalogs), warnings };
}

export function buildOpenRouterImageRequest(input: {
    model: string;
    prompt: string;
    referenceImages?: string[];
    aspectRatio?: string;
}): Record<string, unknown> {
    const { model, prompt, referenceImages = [], aspectRatio } = input;
    return {
        model,
        prompt,
        ...(referenceImages.length > 0
            ? {
                  input_references: referenceImages.map(url => ({
                      type: 'image_url',
                      image_url: { url },
                  })),
              }
            : {}),
        ...(aspectRatio && aspectRatio !== 'auto' ? { aspect_ratio: aspectRatio } : {}),
    };
}

export function openRouterImageResponseToDataUrl(response: OpenRouterImageGenerationResponse): string {
    const image = response.data?.[0];
    if (!image?.b64_json) {
        throw new Error('OpenRouter API returned no image data');
    }
    return `data:${image.media_type || 'image/png'};base64,${image.b64_json}`;
}
