import { afterEach, describe, expect, it } from 'vitest';
import { triggerWithCancel } from '../plugins/hooks';
import { hooksManager } from './hooksManager';

const setHook = (hook: string, command: string, timeout?: number) =>
    hooksManager.applyConfig({ hooks: { [hook]: [{ hooks: [{ type: 'command', command: `cat >/dev/null; ${command}`, timeout }] }] } });

describe('file hook cancellation', () => {
    afterEach(() => hooksManager.applyConfig({ hooks: {} }));

    it('does not add a tool reason to message cancellations', async () => {
        setHook('chat.message.willSend', `echo '{"reason":"message blocked"}'; exit 2`);
        const { output } = await triggerWithCancel('chat.message.willSend', { threadId: 't', content: 'hello', parts: [], model: 'test', providerId: 'test' });
        expect(output).toEqual({ cancel: true });
    });

    it('ignores the block printed by a command that times out', async () => {
        setHook('tool.willExecute', `echo '{"decision":"block","reason":"unfinished"}'; exec sleep 2`, 100);
        const { output } = await triggerWithCancel('tool.willExecute', { tool: 'Write', args: {}, context: { threadId: 't', messageId: 'm' } });
        expect(output).toEqual({});
    });
});
