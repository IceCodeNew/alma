import Database from 'better-sqlite3';
import { beforeEach, expect, it } from 'vitest';
import { resolveCompactionSettings } from './compaction-settings';

let db: Database.Database;
beforeEach(() => {
    db = new Database(':memory:');
    db.exec('CREATE TABLE providers (id TEXT PRIMARY KEY, enabled INTEGER)');
    return () => {
        db.close();
    };
});

it.each([false, true])('ignores a deleted override only until its provider returns (enabled: %s)', enabled => {
    db.exec("INSERT INTO providers VALUES ('dedicated', 1), ('other', 1)");
    const summaryModel = 'dedicated:group/fast:v2';
    const saved = { chat: { autoCompact: { enabled, summaryModel } } };
    const resolve = () => resolveCompactionSettings(saved, db);
    expect(resolve().summaryModel).toBe(summaryModel);
    db.exec("DELETE FROM providers WHERE id = 'dedicated'");
    expect(resolve()).toMatchObject({ enabled, summaryModel: undefined });
    db.exec("INSERT INTO providers VALUES ('dedicated', 0)");
    expect(resolve().summaryModel).toBe(summaryModel);
    db.exec("UPDATE providers SET enabled = 1 WHERE id = 'dedicated'");
    expect(resolve().summaryModel).toBe(summaryModel);
});

it.each([false, true])('keeps the saved model on a provider read error (enabled: %s)', enabled => {
    db.exec('DROP TABLE providers');
    const summaryModel = 'dedicated:fast';
    const saved = { chat: { autoCompact: { enabled, summaryModel } } };
    expect(resolveCompactionSettings(saved, db)).toMatchObject({ enabled, summaryModel });
});

it.each(['plugin:x:p:group/fast', 'invalid', 'broken:', ''])('leaves %j to the existing model resolver', summaryModel => {
    const saved = { chat: { autoCompact: { summaryModel } } };
    expect(resolveCompactionSettings(saved, db).summaryModel).toBe(summaryModel);
});
