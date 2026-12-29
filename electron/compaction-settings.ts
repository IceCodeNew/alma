import type Database from 'better-sqlite3';
import { resolveAutoCompactSettings } from '../shared/lib/autoCompactDefaults';
import { parseModelString } from './model-utils';

export function resolveCompactionSettings(parsedSettings: unknown, db: Database.Database | null) {
    const settings = resolveAutoCompactSettings(parsedSettings);
    const providerId = settings.summaryModel && parseModelString(settings.summaryModel)?.providerId;
    if (!db || !providerId || providerId.startsWith('plugin:')) return settings;
    try {
        const row = db.prepare('SELECT 1 FROM providers WHERE id = ?').get(providerId);
        return row ? settings : { ...settings, summaryModel: undefined };
    } catch {
        return settings;
    }
}
