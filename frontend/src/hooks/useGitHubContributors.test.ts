import { afterEach, describe, expect, it, vi } from 'vitest';
import {
    DEFAULT_GITHUB_REPO,
    fetchGitHubContributors,
    isGitHubAvatarUrl,
    isGitHubProfileUrl,
    parseGitHubContributor,
    parseGitHubContributors,
    resolveGitHubRepo,
} from './useGitHubContributors';

const validContributor = {
    login: 'alice',
    avatar_url: 'https://avatars.githubusercontent.com/u/1?v=4',
    contributions: 12,
    html_url: 'https://github.com/alice',
};

const jsonResponse = (body: unknown, status = 200) =>
    ({
        ok: status >= 200 && status < 300,
        status,
        json: async () => body,
    }) as Response;

describe('resolveGitHubRepo', () => {
    afterEach(() => {
        vi.unstubAllEnvs();
    });

    it('defaults to onemojo-jojo/giki-wallet', () => {
        expect(resolveGitHubRepo(undefined)).toBe(DEFAULT_GITHUB_REPO);
        expect(resolveGitHubRepo('')).toBe(DEFAULT_GITHUB_REPO);
        expect(resolveGitHubRepo('   ')).toBe(DEFAULT_GITHUB_REPO);
    });

    it('accepts a valid VITE_GITHUB_REPO override', () => {
        expect(resolveGitHubRepo('octocat/Hello-World')).toBe('octocat/Hello-World');
        expect(resolveGitHubRepo('  owner_name/repo.name  ')).toBe('owner_name/repo.name');
    });

    it('rejects invalid repository configuration', () => {
        expect(() => resolveGitHubRepo('not-a-repo')).toThrow('Invalid GitHub repository configuration');
        expect(() => resolveGitHubRepo('owner/repo/extra')).toThrow('Invalid GitHub repository configuration');
        expect(() => resolveGitHubRepo('../etc/passwd')).toThrow('Invalid GitHub repository configuration');
        expect(() => resolveGitHubRepo('owner/repo?x=1')).toThrow('Invalid GitHub repository configuration');
        expect(() => resolveGitHubRepo('https://github.com/owner/repo')).toThrow(
            'Invalid GitHub repository configuration',
        );
    });
});

describe('GitHub URL validation', () => {
    it('accepts HTTPS GitHub profile and avatar URLs', () => {
        expect(isGitHubProfileUrl('https://github.com/alice')).toBe(true);
        expect(isGitHubAvatarUrl('https://avatars.githubusercontent.com/u/1?v=4')).toBe(true);
    });

    it('rejects non-HTTPS, unexpected hosts, and malformed URLs', () => {
        expect(isGitHubProfileUrl('http://github.com/alice')).toBe(false);
        expect(isGitHubProfileUrl('https://evil.example/alice')).toBe(false);
        expect(isGitHubProfileUrl('https://github.com.evil.example/alice')).toBe(false);
        expect(isGitHubProfileUrl('javascript:alert(1)')).toBe(false);
        expect(isGitHubProfileUrl('https://user:pass@github.com/alice')).toBe(false);
        expect(isGitHubAvatarUrl('https://github.com/alice.png')).toBe(false);
        expect(isGitHubAvatarUrl('https://avatars.githubusercontent.com.evil.example/u/1')).toBe(false);
        expect(isGitHubAvatarUrl('not-a-url')).toBe(false);
        expect(isGitHubProfileUrl(null)).toBe(false);
    });

    it('rejects GitHub URLs that use a non-default port', () => {
        expect(isGitHubProfileUrl('https://github.com:8443/alice')).toBe(false);
        expect(isGitHubAvatarUrl('https://avatars.githubusercontent.com:8443/u/1')).toBe(false);
    });
});

describe('parseGitHubContributors', () => {
    it('returns only the validated contributor fields', () => {
        expect(
            parseGitHubContributor({
                ...validContributor,
                id: 1,
                type: 'User',
            }),
        ).toEqual(validContributor);
    });

    it('rejects malformed contributor records', () => {
        expect(() => parseGitHubContributor({ ...validContributor, login: 12 })).toThrow(
            'Invalid contributor data from GitHub',
        );
        expect(() => parseGitHubContributor({ ...validContributor, contributions: -1 })).toThrow(
            'Invalid contributor data from GitHub',
        );
        expect(() => parseGitHubContributor({ ...validContributor, contributions: Number.NaN })).toThrow(
            'Invalid contributor data from GitHub',
        );
        expect(() => parseGitHubContributor({ ...validContributor, contributions: Number.POSITIVE_INFINITY })).toThrow(
            'Invalid contributor data from GitHub',
        );
        expect(() =>
            parseGitHubContributor({ ...validContributor, html_url: 'https://evil.example/alice' }),
        ).toThrow('Invalid contributor data from GitHub');
        expect(() =>
            parseGitHubContributor({
                ...validContributor,
                avatar_url: 'http://avatars.githubusercontent.com/u/1',
            }),
        ).toThrow('Invalid contributor data from GitHub');
    });

    it('rejects a non-array payload', () => {
        expect(() => parseGitHubContributors({ broken: true })).toThrow('Invalid response from GitHub');
    });
});

describe('fetchGitHubContributors', () => {
    afterEach(() => {
        vi.unstubAllGlobals();
        vi.unstubAllEnvs();
    });

    it('returns validated contributors from the public GitHub API', async () => {
        const fetchMock = vi.fn().mockResolvedValue(jsonResponse([validContributor]));
        vi.stubGlobal('fetch', fetchMock);

        const contributors = await fetchGitHubContributors('onemojo-jojo/giki-wallet');

        expect(contributors).toEqual([validContributor]);
        expect(fetchMock).toHaveBeenCalledWith(
            'https://api.github.com/repos/onemojo-jojo/giki-wallet/contributors?per_page=100',
            {
                headers: {
                    Accept: 'application/vnd.github+json',
                },
            },
        );
        expect(JSON.stringify(fetchMock.mock.calls[0])).not.toMatch(/Authorization|token/i);
    });

    it('uses the default repository when no override is configured', async () => {
        vi.stubEnv('VITE_GITHUB_REPO', '');
        const fetchMock = vi.fn().mockResolvedValue(jsonResponse([validContributor]));
        vi.stubGlobal('fetch', fetchMock);

        await fetchGitHubContributors();

        expect(fetchMock).toHaveBeenCalledWith(
            'https://api.github.com/repos/onemojo-jojo/giki-wallet/contributors?per_page=100',
            expect.any(Object),
        );
    });

    it('rejects invalid repository configuration before fetching', async () => {
        const fetchMock = vi.fn();
        vi.stubGlobal('fetch', fetchMock);
        vi.stubEnv('VITE_GITHUB_REPO', 'bad repo');

        await expect(fetchGitHubContributors()).rejects.toThrow('Invalid GitHub repository configuration');
        expect(fetchMock).not.toHaveBeenCalled();
    });

    it('throws a clear error for HTTP failures', async () => {
        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({}, 404)));
        await expect(fetchGitHubContributors('onemojo-jojo/giki-wallet')).rejects.toThrow(
            'GitHub repository not found',
        );

        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({}, 403)));
        await expect(fetchGitHubContributors('onemojo-jojo/giki-wallet')).rejects.toThrow(
            'GitHub API rate limit exceeded or access denied',
        );

        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({}, 500)));
        await expect(fetchGitHubContributors('onemojo-jojo/giki-wallet')).rejects.toThrow(
            'Failed to fetch contributors (HTTP 500)',
        );
    });

    it('treats a 204 response as an empty contributor list', async () => {
        vi.stubGlobal(
            'fetch',
            vi.fn().mockResolvedValue({
                ok: true,
                status: 204,
                json: async () => {
                    throw new Error('no body');
                },
            }),
        );

        await expect(fetchGitHubContributors('onemojo-jojo/giki-wallet')).resolves.toEqual([]);
    });

    it('rejects malformed API responses', async () => {
        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ message: 'nope' })));
        await expect(fetchGitHubContributors('onemojo-jojo/giki-wallet')).rejects.toThrow(
            'Invalid response from GitHub',
        );

        vi.stubGlobal(
            'fetch',
            vi.fn().mockResolvedValue(
                jsonResponse([
                    {
                        login: 'alice',
                        avatar_url: 'https://evil.example/avatar.png',
                        contributions: 3,
                        html_url: 'https://github.com/alice',
                    },
                ]),
            ),
        );
        await expect(fetchGitHubContributors('onemojo-jojo/giki-wallet')).rejects.toThrow(
            'Invalid contributor data from GitHub',
        );
    });
});
