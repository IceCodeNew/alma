/**
 * How much command output the model is allowed to read in one tool result.
 *
 * Nothing bounded this before. The foreground shell accumulates every byte a
 * command prints and handed all of it to the model verbatim; the background
 * shell keeps a 200,000-character-per-stream buffer and BashOutput returned
 * that whole buffer. So one `cargo test`, one `npm ci`, one accidental `cat` of
 * a binary could add ~100k tokens to the context -- permanently, since tool
 * results are replayed on every subsequent turn -- and nothing capped the sum.
 *
 * In a benchmark run one task's prompt reached 842k tokens by step 27. Each
 * completion then took 25-55s, and the agent got 40 steps out of its 15-minute
 * budget instead of the ~150 the work needed. It did not fail the task; it ran
 * out of clock reading its own scrollback.
 *
 * The remedy is to clip, keeping both ends: the head carries the command's echo
 * and the first error, the tail carries the verdict; the middle of a 200k-line
 * build log is almost never what the model is reading for. And to say so --
 * output that has been clipped but reports itself complete is a false receipt,
 * and a model that cannot tell reads a truncated log as the whole story.
 */
export const MODEL_OUTPUT_BUDGET = 30_000;

/** Share of the budget spent on the beginning of the output; the rest is the tail. */
const HEAD_SHARE = 0.3;

export type ClippedOutput = {
    text: string;
    /** Characters dropped from the middle. 0 when the output fit. */
    elided: number;
};

export function clipOutputForModel(text: string, budget: number = MODEL_OUTPUT_BUDGET): ClippedOutput {
    if (text.length <= budget) return { text, elided: 0 };

    const headBudget = Math.floor(budget * HEAD_SHARE);
    const tailBudget = budget - headBudget;
    const head = text.slice(0, headBudget);
    const tail = text.slice(text.length - tailBudget);
    const elided = text.length - headBudget - tailBudget;
    const elidedLines = text.slice(headBudget, text.length - tailBudget).split('\n').length - 1;

    const marker =
        `\n\n... [${elided} characters (${elidedLines} lines) elided from the middle of this output — ` +
        `only the first ${headBudget} and last ${tailBudget} characters are shown. ` +
        `Re-run with grep/head/tail/sed, or redirect to a file and Read the part you need, if the middle matters.] ...\n\n`;

    return { text: `${head}${marker}${tail}`, elided };
}

/**
 * Most of one stream that is kept for the archive: that store holds 100 MB in
 * all and drops its oldest files past it, so one runaway command must not take
 * the lot.
 * go-bridge(turns): native_bash.go archiveOutputLimit
 */
export const ARCHIVE_OUTPUT_LIMIT = 4_000_000;

/** What a result's stream was clipped from. `elided` counts what even this copy lacks. */
export type FullOutput = { shown: string; text: string; elided: number };

const fullOutputs = new WeakMap<object, Partial<Record<string, FullOutput>>>();

/**
 * Remembers, beside a tool result, what its clipped streams were clipped from.
 *
 * The clip has to stay in the tool: it is the only bound on a result nothing
 * compacts later. But the cleaner that does compact one saves what it cuts to a
 * file it calls the full output, and it was saving the clipped text, so the
 * middle of a long log was in neither place (#1629).
 */
export function keepFullOutput<T extends { stdout?: string; stderr?: string }>(result: T, full: { stdout?: string; stderr?: string }): T {
    const kept: Partial<Record<string, FullOutput>> = {};
    for (const stream of ['stdout', 'stderr'] as const) {
        const shown = result[stream];
        const raw = full[stream];
        if (typeof shown !== 'string' || typeof raw !== 'string' || shown === raw) continue;
        const archived = clipOutputForModel(raw, ARCHIVE_OUTPUT_LIMIT);
        kept[stream] = { shown, text: archived.text, elided: archived.elided };
    }
    if (kept.stdout || kept.stderr) fullOutputs.set(result, kept);
    return result;
}

/**
 * keepFullOutput for a result a Go turn ran and hands over to be cleaned here,
 * with what it was clipped from beside it.
 * go-bridge(turns): nodebridge TurnToolResultRequest.Full
 */
export function adoptFullOutput(result: unknown, full: unknown): void {
    if (!result || typeof result !== 'object' || !full || typeof full !== 'object') return;
    const kept: Partial<Record<string, FullOutput>> = {};
    for (const stream of ['stdout', 'stderr'] as const) {
        const shown = (result as Record<string, unknown>)[stream];
        const from = (full as Record<string, Partial<FullOutput> | undefined>)[stream];
        if (typeof shown !== 'string' || typeof from?.text !== 'string') continue;
        kept[stream] = { shown, text: from.text, elided: from.elided ?? 0 };
    }
    if (kept.stdout || kept.stderr) fullOutputs.set(result, kept);
}

/** What `result[key]` was clipped from; nothing once a plugin has put other text there. */
export function fullOutputOf(result: object, key: string): FullOutput | undefined {
    const full = fullOutputs.get(result)?.[key];
    return full && (result as Record<string, unknown>)[key] === full.shown ? full : undefined;
}

/**
 * Prefix for a background shell whose own ring buffer overflowed. That loss
 * happens before this module ever sees the text -- the shell keeps the tail and
 * drops the head -- and clipping cannot bring it back, so it is worth naming
 * separately: the remedy is to re-run redirecting to a file, not to re-run with
 * a filter.
 */
export function bufferOverflowNotice(stream: 'stdout' | 'stderr', bufferLimit: number): string {
    return (
        `... [this command has produced more than ${bufferLimit} characters of ${stream}; ` +
        `everything before this point was dropped by the shell buffer and cannot be recovered. ` +
        `Re-run redirecting output to a file if you need the beginning.] ...\n\n`
    );
}
