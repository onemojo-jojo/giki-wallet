import { afterEach, describe, expect, it, vi } from 'vitest';
import {
    CONTRIBUTORS_URL,
    fetchGitHubContributors,
    isGitHubAvatarUrl,
    isGitHubProfileUrl,
    parseGitHubContributor,
    parseGitHubContributors,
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
    });

    it('reads contributors from the shared cache, never from GitHub directly', async () => {
        const fetchMock = vi.fn().mockResolvedValue(jsonResponse([validContributor]));
        vi.stubGlobal('fetch', fetchMock);

        const contributors = await fetchGitHubContributors();

        expect(contributors).toEqual([validContributor]);
        expect(fetchMock).toHaveBeenCalledExactlyOnceWith(CONTRIBUTORS_URL);
        expect(CONTRIBUTORS_URL).toBe('/gh/contributors');
    });

    it('throws a clear error for HTTP failures', async () => {
        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({}, 404)));
        await expect(fetchGitHubContributors()).rejects.toThrow(
            'GitHub repository not found',
        );

        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({}, 403)));
        await expect(fetchGitHubContributors()).rejects.toThrow(
            'GitHub API rate limit exceeded or access denied',
        );

        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({}, 500)));
        await expect(fetchGitHubContributors()).rejects.toThrow(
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

        await expect(fetchGitHubContributors()).resolves.toEqual([]);
    });

    it('rejects malformed API responses', async () => {
        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ message: 'nope' })));
        await expect(fetchGitHubContributors()).rejects.toThrow(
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
        await expect(fetchGitHubContributors()).rejects.toThrow(
            'Invalid contributor data from GitHub',
        );
    });
});
