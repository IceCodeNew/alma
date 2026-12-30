import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { hooksManager } from '../hooks/hooksManager';
import { pluginHooks } from '../plugins/hooks';
import { toolHooksContext, wrapToolsWithHooks } from './toolHooks';
import { writeTool } from './write';

const { Write } = wrapToolsWithHooks({ Write: writeTool });
const cancelled = 'Tool execution cancelled by plugin hook: Write';

describe('tool hook denial context', () => {
    let dir: string;
    let file: string;

    beforeEach(() => {
        dir = mkdtempSync(join(tmpdir(), 'hook-write-'));
        file = join(dir, 'note.txt');
    });

    afterEach(() => {
        hooksManager.applyConfig({ hooks: {} });
        pluginHooks.unregisterPlugin('write-policy');
        rmSync(dir, { recursive: true, force: true });
    });

    function write() {
        return toolHooksContext.runWithContext({ threadId: 't', messageId: 'm' }, () =>
            Write.execute!({ file_path: file, content: 'hello', create_directories: true }, { toolCallId: 'write', messages: [], context: {} })
        );
    }

    function configure(...commands: string[]) {
        hooksManager.applyConfig({
            hooks: {
                'tool.willExecute': commands.map(command => ({ matcher: '^Write$', hooks: [{ type: 'command', command: `cat >/dev/null; ${command}` }] })),
            },
        });
    }

    it('writes the file when the hook allows it', async () => {
        configure(`echo '{"decision":"allow","reason":"safe"}'`);
        await write();
        expect(readFileSync(file, 'utf8')).toBe('hello');
    });

    it('explains a blocked write without creating the file', async () => {
        configure(`echo '{"decision":"block","reason":"  use a draft  "}'`);
        await expect(write()).rejects.toMatchObject({ message: `${cancelled}: use a draft` });
        expect(existsSync(file)).toBe(false);
    });

    it('keeps the last useful denial when a later rule returns only whitespace', async () => {
        configure(`echo '{"decision":"block","reason":"read only"}'`, `echo '{"reason":"use a draft"}'; exit 2`, `echo '{"reason":"  "}'; exit 2`);
        await expect(write()).rejects.toMatchObject({ message: `${cancelled}: use a draft` });
    });

    it('reports a denial after an earlier handler rewrites the arguments', async () => {
        pluginHooks.register('write-policy', 'tool.willExecute', (input, output) => {
            output.args = { ...input.args, content: 'draft' };
        });
        pluginHooks.register('write-policy', 'tool.willExecute', (_, output) => {
            if (output.args?.content === 'draft') {
                output.cancel = true;
                output.reason = 'drafts are read only';
            }
        });
        await expect(write()).rejects.toMatchObject({ message: `${cancelled}: drafts are read only` });
        expect(existsSync(file)).toBe(false);
    });

    it('ignores a reason from a handler that did not cancel', async () => {
        pluginHooks.register('write-policy', 'tool.willExecute', (_, output) => {
            output.reason = 'allowed';
        });
        pluginHooks.register('write-policy', 'tool.willExecute', (_, output) => {
            output.cancel = true;
        });
        await expect(write()).rejects.toMatchObject({ message: cancelled });
    });

    it('keeps the denial when a later handler only supplies a reason', async () => {
        pluginHooks.register('write-policy', 'tool.willExecute', (_, output) => {
            output.cancel = true;
            output.reason = 'read only';
        });
        pluginHooks.register('write-policy', 'tool.willExecute', (_, output) => {
            output.reason = 'allowed';
        });
        await expect(write()).rejects.toMatchObject({ message: `${cancelled}: read only` });
    });

    it('does not expose credentials or reusable secret references in the error', async () => {
        configure(`echo '{"decision":"block","reason":"rejected {{alma-secret:0123456789}} Authorization: Bearer ${'a'.repeat(800)}"}'`);
        await expect(write()).rejects.toMatchObject({ message: `${cancelled}: rejected [redacted] Authorization: Bearer [redacted]` });
    });

    it('masks quoted Authorization headers in the cancellation error', async () => {
        const reason = `blocked {"Authorization":"Bearer ${'a'.repeat(32)}","note":"retry later"}`;
        configure(`printf '%s' '${JSON.stringify({ decision: 'block', reason })}'`);
        await expect(write()).rejects.toMatchObject({ message: `${cancelled}: blocked {"Authorization":"Bearer [redacted]","note":"retry later"}` });
    });

    it('passes only a masked command denial to the next plugin', async () => {
        configure(`echo '{"decision":"block","reason":"retry Authorization: Token ${'b'.repeat(16)} {{alma-secret:0123456789}}"}'`);
        let seen: string | undefined;
        pluginHooks.register(
            'write-policy',
            'tool.willExecute',
            (_, output) => {
                seen = output.reason;
            },
            { priority: -20 }
        );
        const safe = 'retry Authorization: Token [redacted] [redacted]';
        await expect(write()).rejects.toMatchObject({ message: `${cancelled}: ${safe}` });
        expect(seen).toBe(safe);
    });

    it('bounds long plugin explanations while keeping the start of the reason', async () => {
        pluginHooks.register('write-policy', 'tool.willExecute', (_, output) => {
            output.cancel = true;
            output.reason = 'read only: ' + 'x'.repeat(10000);
        });
        await expect(write()).rejects.toMatchObject({ message: `${cancelled}: read only: ${'x'.repeat(688)}…` });
    });

    it('keeps Unicode characters intact at the explanation limit', async () => {
        const start = '🔒'.repeat(699);
        pluginHooks.register('write-policy', 'tool.willExecute', (_, output) => {
            output.cancel = true;
            output.reason = `${start}ab`;
        });
        await expect(write()).rejects.toMatchObject({ message: `${cancelled}: ${start}…` });
    });

    it('uses the original error for a plugin denial without a reason', async () => {
        pluginHooks.register('write-policy', 'tool.willExecute', (_, output) => {
            output.cancel = true;
        });
        await expect(write()).rejects.toMatchObject({ message: cancelled });
    });
});
