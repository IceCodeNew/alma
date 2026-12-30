import { afterEach, describe, expect, it } from 'vitest';
import { hooksManager } from '../hooks/hooksManager';
import { pluginHooks } from '../plugins/hooks';
import { toolHooksContext, wrapToolsWithHooks } from './toolHooks';

describe('tool hook denial context', () => {
    afterEach(() => {
        hooksManager.applyConfig({ hooks: {} });
        pluginHooks.unregisterPlugin('hook-denial-reason-test');
        pluginHooks.unregisterPlugin('hook-denial-reason-first');
        pluginHooks.unregisterPlugin('hook-denial-reason-second');
        toolHooksContext.clearContext();
    });

    it('delivers a command hook reason in the cancelled tool error', async () => {
        let executed = false;
        hooksManager.applyConfig({
            hooks: {
                'tool.willExecute': [
                    {
                        matcher: 'Bash',
                        hooks: [
                            {
                                type: 'command',
                                command: `printf '%s\\n' '{"decision":"block","reason":"rm is blocked; use trash instead"}'`,
                            },
                        ],
                    },
                ],
            },
        });
        const tools = wrapToolsWithHooks({
            Bash: {
                execute: async () => {
                    executed = true;
                    return 'unexpected';
                },
            },
        }) as { Bash: { execute: (input: unknown, options: unknown) => Promise<unknown> } };

        const run = toolHooksContext.runWithContext({ threadId: 'hook-reason-thread', messageId: 'hook-reason-message' }, () =>
            tools.Bash.execute({ command: 'rm file' }, { toolCallId: 'hook-reason-call' })
        );

        await expect(run).rejects.toThrow('rm is blocked; use trash instead');
        expect(executed).toBe(false);
    });

    it('keeps an allowed command hook executable', async () => {
        let executed = false;
        hooksManager.applyConfig({
            hooks: {
                'tool.willExecute': [
                    {
                        matcher: 'Bash',
                        hooks: [{ type: 'command', command: `printf '%s\\n' '{"decision":"allow"}'` }],
                    },
                ],
            },
        });
        const tools = wrapToolsWithHooks({
            Bash: {
                execute: async () => {
                    executed = true;
                    return 'allowed';
                },
            },
        }) as { Bash: { execute: (input: unknown, options: unknown) => Promise<unknown> } };

        const run = toolHooksContext.runWithContext({ threadId: 'hook-allow-thread', messageId: 'hook-allow-message' }, () =>
            tools.Bash.execute({ command: 'echo harmless' }, { toolCallId: 'hook-allow-call' })
        );

        await expect(run).resolves.toBe('allowed');
        expect(executed).toBe(true);
    });

    it('keeps a timed-out command hook from cancelling the tool', async () => {
        let executed = false;
        hooksManager.applyConfig({
            hooks: {
                'tool.willExecute': [
                    {
                        matcher: 'Bash',
                        hooks: [{ type: 'command', command: 'sleep 1', timeout: 20 }],
                    },
                ],
            },
        });
        const tools = wrapToolsWithHooks({
            Bash: {
                execute: async () => {
                    executed = true;
                    return 'after timeout';
                },
            },
        }) as { Bash: { execute: (input: unknown, options: unknown) => Promise<unknown> } };

        const run = toolHooksContext.runWithContext({ threadId: 'hook-timeout-thread', messageId: 'hook-timeout-message' }, () =>
            tools.Bash.execute({ command: 'echo harmless' }, { toolCallId: 'hook-timeout-call' })
        );

        await expect(run).resolves.toBe('after timeout');
        expect(executed).toBe(true);
    });

    it('keeps reasons out of unrelated cancellation outputs', async () => {
        hooksManager.applyConfig({
            hooks: {
                'chat.message.willSend': [
                    {
                        matcher: '.*',
                        hooks: [{ type: 'command', command: `printf '%s\\n' '{"decision":"block","reason":"message blocked"}'` }],
                    },
                ],
            },
        });
        const output: { cancel?: boolean; reason?: string } = {};
        await pluginHooks.trigger(
            'chat.message.willSend',
            { threadId: 'hook-message-thread', content: 'hello', parts: [], model: 'test', providerId: 'test' },
            output
        );

        expect(output).toEqual({ cancel: true });
    });

    it('keeps the existing generic error when a hook supplies no reason', async () => {
        pluginHooks.register('hook-denial-reason-test', 'tool.willExecute', (_input, output) => {
            output.cancel = true;
        });
        const tools = wrapToolsWithHooks({
            Bash: { execute: async () => 'unexpected' },
        }) as { Bash: { execute: (input: unknown, options: unknown) => Promise<unknown> } };

        const run = toolHooksContext.runWithContext({ threadId: 'hook-generic-thread', messageId: 'hook-generic-message' }, () =>
            tools.Bash.execute({ command: 'rm file' }, { toolCallId: 'hook-generic-call' })
        );

        await expect(run).rejects.toThrow('Tool execution cancelled by plugin hook: Bash');
    });

    it('keeps a later denial reason when multiple hooks run', async () => {
        let firstRan = false;
        let executed = false;
        pluginHooks.register('hook-denial-reason-first', 'tool.willExecute', (_input, output) => {
            firstRan = true;
            output.args = { command: 'safe command' };
        });
        pluginHooks.register('hook-denial-reason-second', 'tool.willExecute', (_input, output) => {
            output.cancel = true;
            output.reason = 'the second hook denied this command';
        });
        const tools = wrapToolsWithHooks({
            Bash: {
                execute: async () => {
                    executed = true;
                    return 'unexpected';
                },
            },
        }) as { Bash: { execute: (input: unknown, options: unknown) => Promise<unknown> } };

        const run = toolHooksContext.runWithContext({ threadId: 'hook-multiple-thread', messageId: 'hook-multiple-message' }, () =>
            tools.Bash.execute({ command: 'rm file' }, { toolCallId: 'hook-multiple-call' })
        );

        await expect(run).rejects.toThrow('the second hook denied this command');
        expect(firstRan).toBe(true);
        expect(executed).toBe(false);
    });
});
