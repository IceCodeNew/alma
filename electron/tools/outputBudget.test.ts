import { describe, expect, it } from 'vitest';
import {
    ARCHIVE_OUTPUT_LIMIT,
    MODEL_OUTPUT_BUDGET,
    adoptFullOutput,
    bufferOverflowNotice,
    clipOutputForModel,
    fullOutputOf,
    keepFullOutput,
} from './outputBudget';

describe('clipOutputForModel', () => {
    it('hands output that fits through untouched and calls it complete', () => {
        const text = 'ok\n'.repeat(100);
        const result = clipOutputForModel(text);
        expect(result.text).toBe(text);
        expect(result.elided).toBe(0);
    });

    it('keeps both ends of an oversized log', () => {
        const lines = Array.from({ length: 200_000 }, (_, i) => `line ${i}`);
        const text = lines.join('\n');
        const result = clipOutputForModel(text);

        expect(result.elided).toBeGreaterThan(0);
        // The command's own echo and the first error live at the top; the
        // verdict lives at the bottom. Both survive.
        expect(result.text.startsWith('line 0\n')).toBe(true);
        expect(result.text.endsWith('line 199999')).toBe(true);
        expect(result.text).not.toContain('line 100000\n');
    });

    it('bounds what the model reads, not merely what the shell kept', () => {
        // 200k chars is exactly what one background stream may hold, and what
        // BashOutput used to return in full -- ~50k tokens from a single call.
        const result = clipOutputForModel('x'.repeat(200_000));
        expect(result.text.length).toBeLessThan(MODEL_OUTPUT_BUDGET + 500);
    });

    it('says how much is missing and what to do about it', () => {
        const result = clipOutputForModel('y'.repeat(100_000));
        expect(result.text).toContain('elided from the middle');
        expect(result.text).toContain(String(result.elided));
        expect(result.text).toMatch(/grep|head|tail/);
    });

    it('never silently drops anything: elided is zero exactly when nothing was cut', () => {
        const exact = 'z'.repeat(MODEL_OUTPUT_BUDGET);
        expect(clipOutputForModel(exact).elided).toBe(0);
        expect(clipOutputForModel(exact + 'z').elided).toBeGreaterThan(0);
    });

    it('honours a caller-supplied budget', () => {
        const result = clipOutputForModel('q'.repeat(5_000), 1_000);
        expect(result.elided).toBe(4_000);
        expect(result.text).toContain('q'.repeat(300));
    });
});

describe('keepFullOutput', () => {
    const clipped = (stdout: string, stderr = '') =>
        keepFullOutput({ stdout: clipOutputForModel(stdout).text, stderr: clipOutputForModel(stderr).text }, { stdout, stderr });

    it('remembers what a clipped stream was clipped from, outside the result', () => {
        const log = 'a line of the log\n'.repeat(5_000);
        const result = clipped(log, 'short');
        expect(fullOutputOf(result, 'stdout')).toMatchObject({ text: log, elided: 0 });
        expect(fullOutputOf(result, 'stderr')).toBeUndefined();
        // The result is what the UI stores and a plugin sees.
        expect(Object.keys(result)).toEqual(['stdout', 'stderr']);
        expect(JSON.stringify(result).length).toBeLessThan(40_000);
    });

    it('drops it once a plugin has put other text there', () => {
        const result = clipped('b\n'.repeat(40_000));
        result.stdout = 'what a plugin made of it';
        expect(fullOutputOf(result, 'stdout')).toBeUndefined();
    });

    it('keeps no more of one stream than the archive should hold, and says how much is gone', () => {
        const full = fullOutputOf(clipped('c'.repeat(ARCHIVE_OUTPUT_LIMIT + 1_000)), 'stdout');
        expect(full?.elided).toBe(1_000);
        expect(full?.text.length).toBeLessThan(ARCHIVE_OUTPUT_LIMIT + 1_000);
    });

    it('accepts optional streams such as run_script omitting stderr', () => {
        const raw = 'x'.repeat(300_000);
        const result = keepFullOutput({ stdout: raw.slice(0, 100), stderr: undefined }, { stdout: raw, stderr: undefined });
        expect(fullOutputOf(result, 'stdout')).toMatchObject({ text: raw, elided: 0 });
        expect(fullOutputOf(result, 'stderr')).toBeUndefined();
    });
});

describe('adoptFullOutput', () => {
    it('takes what a Go turn clipped its streams from, as it was sent', () => {
        const result = { stdout: 'head … tail', stderr: 'short' };
        adoptFullOutput(result, { stdout: { text: 'head middle tail', elided: 7 }, exitCode: { text: 'x' } });
        expect(fullOutputOf(result, 'stdout')).toEqual({ shown: 'head … tail', text: 'head middle tail', elided: 7 });
        expect(fullOutputOf(result, 'stderr')).toBeUndefined();
        expect(fullOutputOf(result, 'exitCode')).toBeUndefined();
    });

    it('takes nothing from a request without it, or one it cannot read', () => {
        for (const full of [undefined, null, 'x', [], {}, { stdout: null }, { stdout: { text: 3 } }]) {
            const result = { stdout: 'x' };
            adoptFullOutput(result, full);
            expect(fullOutputOf(result, 'stdout')).toBeUndefined();
        }
        expect(() => adoptFullOutput('text', { stdout: { text: 'x' } })).not.toThrow();
        expect(() => adoptFullOutput(undefined, undefined)).not.toThrow();
    });
});

describe('bufferOverflowNotice', () => {
    it('distinguishes the unrecoverable head loss from a clip', () => {
        const notice = bufferOverflowNotice('stdout', 200_000);
        expect(notice).toContain('200000');
        expect(notice).toContain('stdout');
        expect(notice).toContain('cannot be recovered');
        // The remedy differs from the clip's: re-running with a filter would
        // not bring back output the shell already threw away.
        expect(notice).toContain('redirecting output to a file');
    });
});
