import Database from 'better-sqlite3';
import { beforeEach, expect, it } from 'vitest';
import { resolveAutoCompactSettings, setSummaryProviderMissingCheck } from '../shared/lib/autoCompactDefaults';
import { initCompactionSettings } from './compaction-settings';

let db: Database.Database;
beforeEach(() => {
    db = new Database(':memory:');
    initCompactionSettings(() => db);
    return () => {
        setSummaryProviderMissingCheck(undefined);
        db.close();
    };
});

it('uses the conversation default only while the dedicated provider is missing', () => {
    db.exec(`CREATE TABLE providers (id TEXT PRIMARY KEY, enabled INTEGER);
             INSERT INTO providers VALUES ('dedicated', 1), ('other', 1)`);
    const summaryModel = 'dedicated:group/fast:v2';
    const saved = { chat: { autoCompact: { enabled: false, summaryModel } } };
    const resolve = () => resolveAutoCompactSettings(saved);
    expect(resolve().summaryModel).toBe(summaryModel);
    db.exec("DELETE FROM providers WHERE id = 'dedicated'");
    expect(resolve()).toMatchObject({ enabled: false, summaryModel: undefined });
    db.exec("INSERT INTO providers VALUES ('dedicated', 0)");
    expect(resolve().summaryModel).toBe(summaryModel);
});

it.each(['plugin:x:p:group/fast', 'invalid', 'broken:', ''])('leaves %j to the existing model resolver', summaryModel => {
    const saved = { chat: { autoCompact: { summaryModel } } };
    expect(resolveAutoCompactSettings(saved).summaryModel).toBe(summaryModel);
});
