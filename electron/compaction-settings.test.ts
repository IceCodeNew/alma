import { DatabaseSync } from 'node:sqlite';
import { expect, it, onTestFinished } from 'vitest';
import { resolveCompactionSettings } from './compaction-settings';

it.each([false, true])('ignores the summary model only while its provider is missing (enabled: %s)', enabled => {
    const db = new DatabaseSync(':memory:');
    onTestFinished(() => db.close());
    const summaryModel = 'dedicated:group/fast:v2';
    const saved = { chat: { autoCompact: { enabled, summaryModel } } };
    const resolve = () => resolveCompactionSettings(saved, db);
    expect(resolve()).toMatchObject({ enabled, summaryModel });
    db.exec("CREATE TABLE providers AS SELECT 'off' AS id, 0 AS enabled");
    expect(resolve()).toMatchObject({ enabled, summaryModel: undefined });
    db.exec("INSERT INTO providers VALUES ('dedicated', 1)");
    expect(resolve().summaryModel).toBe(summaryModel);
    for (const model of ['off:fast', 'plugin:x:p:group/fast', 'invalid', 'broken:', '']) {
        saved.chat.autoCompact.summaryModel = model;
        expect(resolve().summaryModel).toBe(model);
    }
});
