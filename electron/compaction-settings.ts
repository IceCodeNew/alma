import { resolveAutoCompactSettings } from '../shared/lib/autoCompactDefaults';
import { parseModelString } from './model-utils';

export function resolveCompactionSettings(parsedSettings: unknown, db: { prepare(sql: string): { get(id: string): unknown } } | null) {
    const settings = resolveAutoCompactSettings(parsedSettings);
    const providerId = settings.summaryModel && parseModelString(settings.summaryModel)?.providerId;
    if (!db || !providerId || providerId.startsWith('plugin:')) return settings;
    try {
        return db.prepare('SELECT 1 FROM providers WHERE id = ?').get(providerId) ? settings : { ...settings, summaryModel: undefined };
    } catch {
        return settings;
    }
}
