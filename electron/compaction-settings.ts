import type Database from 'better-sqlite3';
import { setSummaryProviderMissingCheck } from '../shared/lib/autoCompactDefaults';
import { parseModelString } from './model-utils';

// Check the current database on each resolution. A restored provider should
// immediately reclaim its saved override. Disabled providers still have rows.
export function initCompactionSettings(getDb: () => Database.Database | null): void {
    setSummaryProviderMissingCheck(model => {
        const parsed = parseModelString(model);
        if (!parsed || parsed.providerId.startsWith('plugin:')) return false;
        const db = getDb();
        return db !== null && !db.prepare('SELECT 1 FROM providers WHERE id = ?').get(parsed.providerId);
    });
}
