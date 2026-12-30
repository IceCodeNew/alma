import { afterEach, describe, expect, it } from 'vitest';
import { pluginHooks } from '../plugins/hooks';
import { toolHooksContext, wrapToolsWithHooks } from './toolHooks';

describe('tool hook denial context', () => {
    afterEach(() => {
        pluginHooks.unregisterPlugin('hook-denial-reason-test');
        toolHooksContext.clearContext();
    });

    it('delivers a hook reason in the cancelled tool error', async () => {
        let executed = false;
        pluginHooks.register('hook-denial-reason-test', 'tool.willExecute', (_input, output) => {
            output.cancel = true;
            output.reason = 'rm is blocked; use trash instead';
        });
        const tools = wrapToolsWithHooks({
            Bash: { execute: async () => {
                executed = true;
                return 'unexpected';
            } },
        }) as { Bash: { execute: (input: unknown, options: unknown) => Promise<unknown> } };

        const run = toolHooksContext.runWithContext(
            { threadId: 'hook-reason-thread', messageId: 'hook-reason-message' },
            () => tools.Bash.execute({ command: 'rm file' }, { toolCallId: 'hook-reason-call' }),
        );

        await expect(run).rejects.toThrow('rm is blocked; use trash instead');
        expect(executed).toBe(false);
    });

    it('keeps the existing generic error when a hook supplies no reason', async () => {
        pluginHooks.register('hook-denial-reason-test', 'tool.willExecute', (_input, output) => {
            output.cancel = true;
        });
        const tools = wrapToolsWithHooks({
            Bash: { execute: async () => 'unexpected' },
        }) as { Bash: { execute: (input: unknown, options: unknown) => Promise<unknown> } };

        const run = toolHooksContext.runWithContext(
            { threadId: 'hook-generic-thread', messageId: 'hook-generic-message' },
            () => tools.Bash.execute({ command: 'rm file' }, { toolCallId: 'hook-generic-call' }),
        );

        await expect(run).rejects.toThrow('Tool execution cancelled by plugin hook: Bash');
    });
});
