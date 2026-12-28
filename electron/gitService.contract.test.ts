import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { commit, continueRebase, getBranches, getRebaseProgress, getRebaseStatus, isRebaseInProgress, rebase, resolveConflict } from './gitService';

let tmp: string;
let repo: string;

const git = (cwd: string, ...args: string[]) =>
    execFileSync('git', ['-c', 'user.email=a@b.c', '-c', 'user.name=a', '-c', 'init.defaultBranch=main', ...args], { cwd, encoding: 'utf8' });

beforeAll(() => {
    tmp = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'alma-git-contract-')));
    // The fixture and the service must not inherit a parent Git process's index or editor.
    for (const name of Object.keys(process.env)) {
        if (/^(GIT_|EDITOR$|VISUAL$)/i.test(name)) vi.stubEnv(name, undefined);
    }
    vi.stubEnv('HOME', tmp);
    vi.stubEnv('USERPROFILE', tmp);
    vi.stubEnv('XDG_CONFIG_HOME', path.join(tmp, '.config'));
    vi.stubEnv('GIT_CONFIG_GLOBAL', path.join(tmp, 'gitconfig'));
    vi.stubEnv('GIT_CONFIG_NOSYSTEM', '1');
    vi.stubEnv('GIT_ALLOW_PROTOCOL', 'file');
    vi.stubEnv('LC_ALL', 'C');
    vi.stubEnv('TERM', 'dumb');

    repo = path.join(tmp, 'repo');
    fs.mkdirSync(repo);
    git(repo, 'init', '-q');
    // gitService's own commit runs plain git: give the repo an identity so it
    // does not depend on the machine's (a Linux account with no full name has none).
    git(repo, 'config', 'user.email', 'test@example.invalid');
    git(repo, 'config', 'user.name', 'Alma Test');
    fs.writeFileSync(path.join(repo, 'a.txt'), 'a\n');
    git(repo, 'add', 'a.txt');
    git(repo, 'commit', '-q', '-m', 'init');
});

afterAll(() => {
    vi.unstubAllEnvs();
    fs.rmSync(tmp, { recursive: true, force: true });
});

describe('resolveConflict containment', () => {
    it('writes and stages a file inside the repository', async () => {
        await resolveConflict(repo, 'a.txt', 'resolved\n');
        expect(fs.readFileSync(path.join(repo, 'a.txt'), 'utf8')).toBe('resolved\n');
        expect(git(repo, 'diff', '--cached', '--name-only').trim()).toBe('a.txt');
    });

    it('refuses a path outside the repository and writes nothing', async () => {
        await expect(resolveConflict(repo, '../ct-outside.txt', 'escaped\n')).rejects.toThrow('Access denied');
        expect(fs.existsSync(path.join(tmp, 'ct-outside.txt'))).toBe(false);
        // A sibling whose name extends the repo's is outside too.
        await expect(resolveConflict(repo, '../repo-evil/x.txt', 'escaped\n')).rejects.toThrow('Access denied');
        expect(fs.existsSync(path.join(tmp, 'repo-evil'))).toBe(false);
    });

    it('refuses an absolute path elsewhere and the repository root', async () => {
        await expect(resolveConflict(repo, path.join(tmp, 'abs.txt'), 'x')).rejects.toThrow('Access denied');
        await expect(resolveConflict(repo, '.', 'x')).rejects.toThrow('Access denied');
    });

    it('refuses a write that escapes through a symlink in the checkout', async () => {
        const outside = path.join(tmp, 'outside');
        fs.mkdirSync(outside);
        fs.symlinkSync(outside, path.join(repo, 'link'), 'dir');
        await expect(resolveConflict(repo, 'link/x.txt', 'escaped\n')).rejects.toThrow('Access denied');
        expect(fs.existsSync(path.join(outside, 'x.txt'))).toBe(false);
    });
});

describe('getBranches', () => {
    it('marks remote-tracking branches as remote', async () => {
        const bare = path.join(tmp, 'bare.git');
        git(tmp, 'init', '-q', '--bare', bare);
        git(repo, 'remote', 'add', 'origin', bare);
        git(repo, 'push', '-q', '-u', 'origin', 'main');
        git(repo, 'branch', 'feature/x');

        const branches = await getBranches(repo);
        const byName = Object.fromEntries(branches.map(b => [b.name, b]));
        expect(byName['main']).toMatchObject({ remote: false, current: true, upstream: 'origin/main' });
        // A slash in a local branch name must not make it look remote.
        expect(byName['feature/x']).toMatchObject({ remote: false });
        expect(byName['origin/main']).toMatchObject({ remote: true });
    });
});

it.each(['merge', 'apply'])('tracks a stopped %s rebase in a worktree', async backend => {
    const upstream = backend + '-base';
    const main = path.join(tmp, upstream);
    const wt = path.join(tmp, backend);
    git(repo, 'worktree', 'add', '-q', '-b', upstream, main);
    git(repo, 'worktree', 'add', '-q', '-b', backend, wt);
    git(wt, 'config', 'rebase.backend', backend);
    for (const [dir, text] of [[main, 'main'], [wt, 'one'], [wt, 'two']]) {
        fs.writeFileSync(path.join(dir, 'a.txt'), text + '\n');
        git(dir, 'commit', '-qam', text);
    }

    const idle = { inProgress: false, progress: null };
    expect(await isRebaseInProgress(wt)).toBe(false);
    expect(await getRebaseStatus(wt)).toEqual(idle);
    const start = await rebase(wt, upstream);
    expect(await isRebaseInProgress(wt)).toBe(true);
    if (backend === 'apply') {
        expect(await getRebaseStatus(wt)).toEqual({ inProgress: true, progress: null });
        return;
    }
    expect(start).toEqual({ success: false, hasConflicts: true });
    for (const current of [1, 2]) {
        const progress = { current, total: 2 };
        expect(await getRebaseStatus(wt)).toEqual({ inProgress: true, progress });
        expect(await getRebaseProgress(wt)).toEqual(progress);
        await resolveConflict(wt, 'a.txt', 'combined ' + current + '\n');
        expect(await continueRebase(wt)).toEqual({ success: current === 2, hasMoreConflicts: current === 1 });
    }
    expect(await getRebaseStatus(wt)).toEqual(idle);
    expect(await isRebaseInProgress(wt)).toBe(false);
});

describe('commit error message', () => {
    it("keeps git's own explanation when nothing is staged", async () => {
        git(repo, 'commit', '-q', '-m', 'flush staged');
        await expect(commit(repo, 'nothing')).rejects.toThrow(/nothing (added )?to commit|working tree clean/);
    });
});
