import type Database from 'better-sqlite3';
import { resolveAutoCompactSettings, type AutoCompactSettings } from '../shared/lib/autoCompactDefaults';
import { parseModelString } from './model-utils';

// Manual compaction also uses the override when automatic compaction is off.
export function resolveCompactionSettings(parsedSettings: unknown, db: Database.Database | null): AutoCompactSettings {
    const settings = resolveAutoCompactSettings(parsedSettings);
    if (!db || !settings.summaryModel) return settings;
    const parsed = parseModelString(settings.summaryModel);
    if (!parsed || parsed.providerId.startsWith('plugin:')) return settings;

    // Only a missing row clears this request's override. A disabled provider
    // still has a row, and restoring the same ID revives the saved choice.
    try {
        if (!db.prepare('SELECT 1 FROM providers WHERE id = ?').get(parsed.providerId)) {
            settings.summaryModel = undefined;
        }
    } catch {
        // A failed probe proves nothing. Leave errors to the provider lookup
        // if the turn actually needs a summary model.
    }
    return settings;
}
