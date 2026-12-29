/**
 * Shipped defaults for chat auto-compaction, in one place.
 *
 * Why this file exists: the renderer seeds `settings.chat.autoCompact` from
 * `settingsApiService`'s `defaultSettings` the first time the app writes
 * settings, but the Express server reads `settings.settingsData` straight out
 * of SQLite with no defaults layer. Any server-side turn that runs before the
 * renderer has ever saved settings — a headless server (`ALMA_HEADLESS`), a
 * fresh profile, an eval/benchmark harness — therefore saw
 * `chat.autoCompact === undefined` and treated compaction as DISABLED, while
 * the same build with a UI attached has it ENABLED at 80%.
 *
 * The consequence is not cosmetic: with compaction off, a turn that grows past
 * the model's context window dies with a provider "prompt is too long" error
 * and the whole turn is lost, instead of being summarized and continued.
 *
 * A deleted provider leaves a stale summary model in storage. Treat that
 * override as absent for this request only. Preserve an explicit opt-out.
 */

export interface AutoCompactSettings {
    enabled: boolean;
    threshold: number;
    keepRecentMessages: number;
    summaryModel?: string;
}

export const AUTO_COMPACT_DEFAULTS: AutoCompactSettings = {
    enabled: true,
    threshold: 80,
    keepRecentMessages: 4,
};

// The server supplies the lookup so shared settings code need not load SQLite.
let summaryProviderMissing: ((model: string) => boolean) | undefined;

export function setSummaryProviderMissingCheck(check: typeof summaryProviderMissing): void {
    summaryProviderMissing = check;
}

/**
 * Resolve `settings.chat.autoCompact` against the shipped defaults.
 * Accepts the raw parsed settings object (or null/undefined for "no settings
 * stored yet") and always returns a usable configuration.
 */
export function resolveAutoCompactSettings(parsedSettings: unknown): AutoCompactSettings {
    const raw = (parsedSettings as { chat?: { autoCompact?: unknown } } | null | undefined)?.chat?.autoCompact;
    if (!raw || typeof raw !== 'object') return { ...AUTO_COMPACT_DEFAULTS };
    const stored = raw as Partial<AutoCompactSettings>;
    return {
        enabled: typeof stored.enabled === 'boolean' ? stored.enabled : AUTO_COMPACT_DEFAULTS.enabled,
        threshold: typeof stored.threshold === 'number' && Number.isFinite(stored.threshold) ? stored.threshold : AUTO_COMPACT_DEFAULTS.threshold,
        keepRecentMessages:
            typeof stored.keepRecentMessages === 'number' && Number.isFinite(stored.keepRecentMessages)
                ? stored.keepRecentMessages
                : AUTO_COMPACT_DEFAULTS.keepRecentMessages,
        summaryModel: typeof stored.summaryModel === 'string' && !summaryProviderMissing?.(stored.summaryModel) ? stored.summaryModel : undefined,
    };
}
