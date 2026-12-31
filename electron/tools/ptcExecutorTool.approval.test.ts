/**
 * run_script's approval request carries isSubagent like Bash's: a
 * subagent's script is approved without a card (Decide /
 * approvalWithoutAsking skip metadata.isSubagent), so it cannot leave a
 * thread waiting on a card no row shows (issue #118).
 */
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const home = fs.mkdtempSync(path.join(os.tmpdir(), 'alma-ptc-archive-'));
for (const [k, v] of Object.entries({ HOME: home, USERPROFILE: home, XDG_DATA_HOME: path.join(home, 'xdg'), ALMA_TOOL_OVERFLOW: '1' })) vi.stubEnv(k, v);

const mocks = vi.hoisted(() => ({
    approval: vi.fn(),
    sandbox: vi.fn(),
}));
vi.mock('../tool-approval', () => ({ requestToolApproval: mocks.approval }));
vi.mock('../bunSandbox', () => ({ bunSandbox: { executeAndWait: mocks.sandbox } }));
vi.mock('../database-sqlite', () => ({ databaseService: { getSettings: () => null } }));

const { ARCHIVE_OUTPUT_LIMIT } = await import('./outputBudget');
const { OVERFLOW_DIR } = await import('./overflowStore');
const { createPtcExecutorTool } = await import('./ptcExecutorTool');
const { toolHooksContext, wrapToolsWithHooks } = await import('./toolHooks');

type RunScript = { execute: (input: unknown, options: unknown) => Promise<unknown> };

function denied() {
    mocks.approval.mockResolvedValue({ requestId: 'r', approved: false, reason: 'denied', action: 'deny' });
}

afterEach(() => vi.clearAllMocks());
afterAll(() => {
    fs.rmSync(home, { recursive: true, force: true });
    vi.unstubAllEnvs();
});

describe('run_script approval metadata', () => {
    it('marks a subagent run so its approval is skipped like its Bash calls', async () => {
        denied();
        const t = createPtcExecutorTool({}) as RunScript;
        await expect(
            toolHooksContext.runWithContext({ threadId: 'th', messageId: 'm', sessionId: 'subagent:run-1' }, () =>
                t.execute({ description: 'say hi', code: 'console.log(1)' }, { toolCallId: 'call-1' })
            )
        ).rejects.toThrow();
        expect(mocks.approval.mock.calls[0][0]).toMatchObject({
            source: 'ptc',
            threadId: 'th',
            metadata: { toolCallId: 'call-1', isSubagent: true },
        });
        expect(mocks.sandbox).not.toHaveBeenCalled();
    });

    it('marks a main-thread run as not a subagent so its card still asks', async () => {
        denied();
        const t = createPtcExecutorTool({}) as RunScript;
        await expect(
            toolHooksContext.runWithContext({ threadId: 'th', messageId: 'm' }, () =>
                t.execute({ description: 'say hi', code: 'console.log(1)' }, { toolCallId: 'call-2' })
            )
        ).rejects.toThrow();
        expect(mocks.approval.mock.calls[0][0].metadata).toMatchObject({ toolCallId: 'call-2', isSubagent: false });
    });
});

describe('run_script >256K archival through toolHooks', () => {
    const { run_script } = wrapToolsWithHooks({ run_script: createPtcExecutorTool({}) }) as { run_script: RunScript };
    const runWrapped = (stdout: string, stderr = '') => {
        mocks.approval.mockResolvedValueOnce({ approved: true });
        mocks.sandbox.mockResolvedValueOnce({ success: true, stdout, stderr, exitCode: 0 });
        return toolHooksContext.runWithContext({ threadId: 'th', messageId: 'm' }, () =>
            run_script.execute({ description: 'big', code: 'console.log(1)', language: 'javascript' }, { toolCallId: 'call-big' })
        ) as Promise<{ success: boolean; stdout?: string; stderr?: string }>;
    };
    const readArchive = (prefix: string) => {
        const files = fs.readdirSync(OVERFLOW_DIR);
        expect(files).toEqual([expect.stringMatching(new RegExp(`^${prefix}`))]);
        const file = path.join(OVERFLOW_DIR, files[0]);
        return { file, saved: fs.readFileSync(file, 'utf8') };
    };
    beforeEach(() => fs.rmSync(OVERFLOW_DIR, { recursive: true, force: true }));

    it.each([
        ['stdout', `HEAD_MARK\n\x1b[32m${'m'.repeat(270_000)}\x1b[0m\nTAIL_PAST_256K\n`, '', 'HEAD_MARK', 'TAIL_PAST_256K'],
        ['stderr', 'ok\n', `ERR_HEAD\n${'e'.repeat(270_000)}\nERR_TAIL_PAST_256K\n`, 'ERR_HEAD', 'ERR_TAIL_PAST_256K'],
    ] as const)('writes one full archive with real tail for %s >256k', async (field, stdout, stderr, head, tail) => {
        const res = await runWrapped(stdout, stderr);
        const { file, saved } = readArchive(`run_script-${field}-`);
        expect(res.success).toBe(true);
        for (const s of [res[field], saved]) {
            expect(s).toMatch(new RegExp(`${head}[\\s\\S]*${tail}`));
            expect(s).not.toContain('hard-capped');
        }
        expect(res[field]).toContain(`Full output (4 lines, ${Buffer.byteLength(saved, 'utf8')} bytes) saved to ${file}`);
    });

    it('bounds streams over ARCHIVE_OUTPUT_LIMIT to one archive and reports elided chars', async () => {
        const res = await runWrapped('A'.repeat(ARCHIVE_OUTPUT_LIMIT + 50_000));
        expect(res.success).toBe(true);
        expect(res.stdout).not.toMatch(/hard-capped|Full output \(/);
        expect(res.stdout).toContain('Output without 50000 characters of its middle');
        expect(readArchive('run_script-stdout-').saved.length).toBeLessThan(ARCHIVE_OUTPUT_LIMIT + 1_000);
    });
});
