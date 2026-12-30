import { describe, expect, it, vi } from 'vitest';
import { applyHookResult } from './hooksManager';

describe('file hook result forwarding', () => {
    it('keeps a tool denial reason on the tool hook output', () => {
        const output: Record<string, unknown> = {};
        const log = vi.spyOn(console, 'log').mockImplementation(() => {});
        try {
            applyHookResult(
                'tool.willExecute',
                {
                    exitCode: 0,
                    stdout: '{"decision":"block","reason":"rm is blocked; use trash instead"}',
                    stderr: '',
                    decision: 'block',
                    reason: 'rm is blocked; use trash instead',
                },
                output
            );
        } finally {
            log.mockRestore();
        }

        expect(output).toEqual({
            cancel: true,
            reason: 'rm is blocked; use trash instead',
        });
    });

    it('does not add a reason to unrelated cancellation outputs', () => {
        const output: Record<string, unknown> = {};
        const log = vi.spyOn(console, 'log').mockImplementation(() => {});
        try {
            applyHookResult(
                'chat.message.willSend',
                { exitCode: 2, stdout: '', stderr: '', reason: 'message blocked' },
                output
            );
        } finally {
            log.mockRestore();
        }

        expect(output).toEqual({ cancel: true });
    });

    it('leaves allow and timeout results uncancelled', () => {
        const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
        try {
            const allowed: Record<string, unknown> = {};
            applyHookResult('tool.willExecute', { exitCode: 0, stdout: '{"decision":"allow"}', stderr: '', decision: 'allow' }, allowed);
            expect(allowed).toEqual({});

            const timedOut: Record<string, unknown> = {};
            applyHookResult('tool.willExecute', { exitCode: 1, stdout: '', stderr: '', reason: 'hook timed out', timedOut: true }, timedOut);
            expect(timedOut).toEqual({});
        } finally {
            warn.mockRestore();
        }
    });
});
