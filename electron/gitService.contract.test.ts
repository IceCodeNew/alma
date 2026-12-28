import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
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
    // Both the fixtures and gitService spawn Git. A parent Git process can
    // pass down its own repository, index, editor and configuration overrides.
    for (const name of Object.keys(process.env)) {
        if (/^GIT_/i.test(name)) vi.stubEnv(name, undefined);
    }
    vi.stubEnv('HOME', tmp);
    vi.stubEnv('USERPROFILE', tmp);
    vi.stubEnv('XDG_CONFIG_HOME', path.join(tmp, '.config'));
    vi.stubEnv('GIT_CONFIG_GLOBAL', path.join(tmp, 'gitconfig'));
    vi.stubEnv('GIT_CONFIG_NOSYSTEM', '1');
    vi.stubEnv('GIT_ALLOW_PROTOCOL', 'file');
    vi.stubEnv('LC_ALL', 'C');
    vi.stubEnv('TERM', 'dumb');
    vi.stubEnv('VISUAL', undefined);
    vi.stubEnv('EDITOR', undefined);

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

describe('rebase in a worktree', () => {
    let worktree: string;

    beforeEach(() => {
        const root = fs.mkdtempSync(path.join(tmp, 'rebase-'));
        const main = path.join(root, 'main');
        worktree = path.join(root, 'worktree');
        const commitText = (dir: string, text: string) => {
            fs.writeFileSync(path.join(dir, 'a.txt'), text);
            git(dir, 'add', 'a.txt');
            git(dir, 'commit', '-q', '-m', text);
        };
        git(tmp, 'init', '-q', main);
        git(main, 'config', 'user.email', 'test@example.invalid');
        git(main, 'config', 'user.name', 'Alma Test');
        commitText(main, 'base\n');
        git(main, 'worktree', 'add', '-q', '-b', 'topic', worktree);
        commitText(main, 'main\n');
        commitText(worktree, 'one\n');
        commitText(worktree, 'two\n');
    });

    it('is reported and continues through each conflict with no editor to open', async () => {
        expect(await isRebaseInProgress(worktree)).toBe(false);
        expect(await getRebaseStatus(worktree)).toEqual({ inProgress: false, progress: null });
        expect(await rebase(worktree, 'main')).toEqual({ success: false, hasConflicts: true });
        expect(await isRebaseInProgress(worktree)).toBe(true);
        expect(await getRebaseStatus(worktree)).toEqual({ inProgress: true, progress: { current: 1, total: 2 } });
        expect(await getRebaseProgress(worktree)).toEqual({ current: 1, total: 2 });
        await resolveConflict(worktree, 'a.txt', 'main and one\n');
        expect(await continueRebase(worktree)).toEqual({ success: false, hasMoreConflicts: true });
        expect(await getRebaseStatus(worktree)).toEqual({ inProgress: true, progress: { current: 2, total: 2 } });
        expect(await getRebaseProgress(worktree)).toEqual({ current: 2, total: 2 });
        await resolveConflict(worktree, 'a.txt', 'main and two\n');
        expect(await continueRebase(worktree)).toEqual({ success: true, hasMoreConflicts: false });
        expect(await getRebaseStatus(worktree)).toEqual({ inProgress: false, progress: null });
        expect(await isRebaseInProgress(worktree)).toBe(false);
    });

    it('reports a stopped apply rebase even when Git provides no progress counters', async () => {
        git(worktree, 'config', 'rebase.backend', 'apply');
        await rebase(worktree, 'main');
        expect(await getRebaseStatus(worktree)).toEqual({ inProgress: true, progress: null });
    });
});

describe('commit error message', () => {
    it("keeps git's own explanation when nothing is staged", async () => {
        git(repo, 'commit', '-q', '-m', 'flush staged');
        await expect(commit(repo, 'nothing')).rejects.toThrow(/nothing (added )?to commit|working tree clean/);
    });
});
