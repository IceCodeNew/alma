import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterAll, beforeEach, describe, expect, it } from 'vitest';

const ENV_KEYS = ['HOME', 'USERPROFILE', 'XDG_DATA_HOME', 'ALMA_HEADLESS', 'ALMA_TOOL_APPROVAL', 'ALMA_TEST_BUN_PATH', 'ALMA_TOOL_OVERFLOW'] as const;
const savedEnv = Object.fromEntries(ENV_KEYS.map(key => [key, process.env[key]])) as Record<(typeof ENV_KEYS)[number], string | undefined>;

const home = process.platform === 'win32' ? null : fs.mkdtempSync(path.join(os.tmpdir(), 'alma-ptc-archive-'));
if (home) {
    const binPath = path.join(home, 'fake-bun.sh');
    fs.writeFileSync(
        binPath,
        `#!/bin/sh\nexec "${process.execPath}" -e "const fs = require('node:fs'); const src = fs.readFileSync(process.argv[1], 'utf8'); const i = src.indexOf('//RUN_JS\\n'); if (i < 0) process.exit(2); new Function(src.slice(i + 9))();" "$2"\n`,
        { mode: 0o755 }
    );
    process.env.HOME = home;
    process.env.USERPROFILE = home;
    process.env.XDG_DATA_HOME = path.join(home, 'xdg');
    process.env.ALMA_HEADLESS = '1';
    process.env.ALMA_TOOL_APPROVAL = 'auto';
    process.env.ALMA_TEST_BUN_PATH = binPath;
    delete process.env.ALMA_TOOL_OVERFLOW;
}

const { ARCHIVE_OUTPUT_LIMIT } = await import('./outputBudget');
const { OVERFLOW_DIR } = await import('./overflowStore');
const { createPtcExecutorTool } = await import('./ptcExecutorTool');
const { toolHooksContext, wrapToolsWithHooks } = await import('./toolHooks');

type WrappedRunScript = {
    execute: (
        input: { description: string; code: string; language?: 'typescript' | 'javascript' },
        options: { toolCallId: string }
    ) => Promise<{
        success: boolean;
        stdout?: string;
        stderr?: string;
    }>;
};

function runWrapped(code: string) {
    const tools = wrapToolsWithHooks({ run_script: createPtcExecutorTool({}) }) as { run_script: WrappedRunScript };
    return toolHooksContext.runWithContext({ threadId: 'th-archive', messageId: 'msg-archive' }, () =>
        tools.run_script.execute({ description: 'emit large output', code: `//RUN_JS\n${code}`, language: 'javascript' }, { toolCallId: 'call-big' })
    );
}

afterAll(() => {
    if (home) {
        fs.rmSync(home, { recursive: true, force: true });
    }
    for (const key of ENV_KEYS) {
        const prev = savedEnv[key];
        if (prev === undefined) delete process.env[key];
        else process.env[key] = prev;
    }
});

describe.skipIf(process.platform === 'win32')('run_script >256K archival through toolHooks', () => {
    beforeEach(() => {
        fs.rmSync(OVERFLOW_DIR, { recursive: true, force: true });
    });

    it('writes one full archive and preserves the real tail when stdout exceeds 256k chars', async () => {
        const res = await runWrapped(`process.stdout.write('HEAD_MARK\\n' + '\\x1b[32m' + 'm'.repeat(270_000) + '\\x1b[0m\\n' + 'TAIL_PAST_256K\\n');`);

        expect(res.success).toBe(true);
        const stdout = res.stdout ?? '';
        expect(stdout).toContain('HEAD_MARK');
        expect(stdout).toContain('TAIL_PAST_256K');
        expect(stdout).not.toContain('hard-capped');

        const files = fs.readdirSync(OVERFLOW_DIR).filter(f => f.startsWith('run_script-stdout-'));
        expect(files).toHaveLength(1);
        const saved = fs.readFileSync(path.join(OVERFLOW_DIR, files[0]), 'utf8');
        expect(saved).toContain('HEAD_MARK');
        expect(saved).toContain('TAIL_PAST_256K');
        expect(saved).not.toContain('hard-capped');
        expect(stdout).toContain(path.join(OVERFLOW_DIR, files[0]));
        expect(stdout).toContain(`Full output (4 lines, ${Buffer.byteLength(saved, 'utf8')} bytes)`);
    });

    it('writes one full archive and preserves the real tail when stderr exceeds 256k chars', async () => {
        const res = await runWrapped(`process.stdout.write('ok\\n'); process.stderr.write('ERR_HEAD\\n' + 'e'.repeat(270_000) + '\\nERR_TAIL_PAST_256K\\n');`);

        expect(res.success).toBe(true);
        const stderr = res.stderr ?? '';
        expect(stderr).toContain('ERR_HEAD');
        expect(stderr).toContain('ERR_TAIL_PAST_256K');
        expect(stderr).not.toContain('hard-capped');

        const files = fs.readdirSync(OVERFLOW_DIR).filter(f => f.startsWith('run_script-stderr-'));
        expect(files).toHaveLength(1);
        const saved = fs.readFileSync(path.join(OVERFLOW_DIR, files[0]), 'utf8');
        expect(saved).toContain('ERR_HEAD');
        expect(saved).toContain('ERR_TAIL_PAST_256K');
        expect(saved).not.toContain('hard-capped');
        expect(stderr).toContain(path.join(OVERFLOW_DIR, files[0]));
    });

    it('bounds streams over ARCHIVE_OUTPUT_LIMIT to one archive and reports elided chars', async () => {
        const extra = 50_000;
        const res = await runWrapped(`process.stdout.write('A'.repeat(${ARCHIVE_OUTPUT_LIMIT + extra}));`);

        expect(res.success).toBe(true);
        const stdout = res.stdout ?? '';
        expect(stdout).not.toContain('hard-capped');
        expect(stdout).not.toContain('Full output (');
        expect(stdout).toContain(`Output without ${extra} characters of its middle`);

        const files = fs.readdirSync(OVERFLOW_DIR).filter(f => f.startsWith('run_script-stdout-'));
        expect(files).toHaveLength(1);
        const saved = fs.readFileSync(path.join(OVERFLOW_DIR, files[0]), 'utf8');
        expect(saved.length).toBeLessThan(ARCHIVE_OUTPUT_LIMIT + 1_000);
    });
});
