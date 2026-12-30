import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { hooksManager } from '../hooks/hooksManager';
import { pluginHooks, type HookHandler, type ToolWillExecuteOutput } from '../plugins/hooks';
import { toolHooksContext, wrapToolsWithHooks } from './toolHooks';
import { writeTool } from './write';

type Rule = string | { decision?: string; reason?: string; exit?: number };
const { Write } = wrapToolsWithHooks({ Write: writeTool });
const cancelled = 'Tool execution cancelled by plugin hook: Write';
const ref = '{{alma-secret:0123456789}}';
const quotedHdr = (v: string) => `blocked {"Authorization":"Bearer ${v}","note":"retry later"}`;

const toHook = (rule: Rule) => {
    const { exit, ...payload } = typeof rule === 'string' ? { decision: 'block', reason: rule } : rule;
    const command = `cat >/dev/null; printf '%s' '${JSON.stringify(payload)}'${exit ? `; exit ${exit}` : ''}`;
    return { matcher: '^Write$', hooks: [{ type: 'command' as const, command }] };
};

describe('tool hook denial context', () => {
    let dir: string;
    const file = () => join(dir, 'note.txt');

    beforeEach(() => {
        dir = mkdtempSync(join(tmpdir(), 'hook-write-'));
    });

    afterEach(() => {
        hooksManager.applyConfig({ hooks: {} });
        pluginHooks.unregisterPlugin('write-policy');
        rmSync(dir, { recursive: true, force: true });
    });

    const write = () =>
        toolHooksContext.runWithContext({ threadId: 't', messageId: 'm' }, () =>
            Write.execute!({ file_path: file(), content: 'hello', create_directories: true }, { toolCallId: 'write', messages: [], context: {} })
        );
    const configure = (...rules: Rule[]) => hooksManager.applyConfig({ hooks: { 'tool.willExecute': rules.map(toHook) } });
    const register = (fn: HookHandler<'tool.willExecute'>, priority?: number) => pluginHooks.register('write-policy', 'tool.willExecute', fn, { priority });
    const expectDenied = async (reason?: string) => {
        await expect(write()).rejects.toMatchObject({ message: reason ? `${cancelled}: ${reason}` : cancelled });
        expect(existsSync(file())).toBe(false);
    };

    it('writes the file when the hook allows it', async () => {
        configure({ decision: 'allow', reason: 'safe' });
        await write();
        expect(readFileSync(file(), 'utf8')).toBe('hello');
    });

    it.each<[string, Rule[], string]>([
        ['explains a blocked write without creating the file', ['  use a draft  '], 'use a draft'],
        ['keeps last nonblank denial', ['read only', { reason: 'use a draft', exit: 2 }, { reason: '  ', exit: 2 }], 'use a draft'],
        ['masks credentials and refs', [`rejected ${ref} Authorization: Bearer ${'a'.repeat(800)}`], 'rejected [redacted] Authorization: Bearer [redacted]'],
        ['masks quoted Authorization headers', [quotedHdr('a'.repeat(32))], quotedHdr('[redacted]')],
    ])('%s', async (_, rules, expected) => {
        configure(...rules);
        await expectDenied(expected);
    });

    it.each<[string, Partial<ToolWillExecuteOutput>[], string | undefined]>([
        ['ignores a reason from a handler that did not cancel', [{ reason: 'allowed' }, { cancel: true }], undefined],
        ['keeps the denial when a later handler only supplies a reason', [{ cancel: true, reason: 'read only' }, { reason: 'allowed' }], 'read only'],
        ['bounds long plugin reasons while keeping the start', [{ cancel: true, reason: 'read only: ' + 'x'.repeat(10000) }], `read only: ${'x'.repeat(688)}…`],
        ['keeps Unicode characters intact at the explanation limit', [{ cancel: true, reason: `${'🔒'.repeat(699)}ab` }], `${'🔒'.repeat(699)}…`],
        ['uses the original error for a plugin denial without a reason', [{ cancel: true }], undefined],
    ])('%s', async (_, patches, expected) => {
        for (const patch of patches) register((_, output) => void Object.assign(output, patch));
        await expectDenied(expected);
    });

    it('reports a denial after an earlier handler rewrites the arguments', async () => {
        register((input, output) => {
            output.args = { ...input.args, content: 'draft' };
        });
        register((_, output) => {
            if (output.args?.content === 'draft') Object.assign(output, { cancel: true, reason: 'drafts are read only' });
        });
        await expectDenied('drafts are read only');
    });

    it('passes only a masked command denial to the next plugin', async () => {
        configure(`retry Authorization: Token ${'b'.repeat(16)} ${ref}`);
        let seen: string | undefined;
        register((_, output) => {
            seen = output.reason;
        }, -20);
        const safe = 'retry Authorization: Token [redacted] [redacted]';
        await expectDenied(safe);
        expect(seen).toBe(safe);
    });
});
