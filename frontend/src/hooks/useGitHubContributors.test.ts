import { afterEach, describe, expect, it, vi } from 'vitest';
import { fetchGitHubContributors } from './useGitHubContributors';

const mockFetch = (implementation: typeof fetch) => {
    vi.stubGlobal('fetch', implementation);
};

describe('fetchGitHubContributors', () => {
    afterEach(() => {
        vi.unstubAllGlobals();
    });

    it('returns validated contributors from the GitHub API', async () => {
        mockFetch(
            vi.fn().mockResolvedValue({
                ok: true,
                status: 200,
                json: async () => [
                    {
                        login: 'alice',
                        avatar_url: 'https://avatars.githubusercontent.com/u/1',
                        contributions: 12,
                        html_url: 'https://github.com/alice',
                    },
                    {
                        login: 'ignore-me',
                        contributions: 'not-a-number',
                    },
                ],
            }),
        );

        const contributors = await fetchGitHubContributors('onemojo-jojo/giki-wallet');

        expect(contributors).toEqual([
            {
                login: 'alice',
                avatar_url: 'https://avatars.githubusercontent.com/u/1',
                contributions: 12,
                html_url: 'https://github.com/alice',
            },
        ]);
        expect(fetch).toHaveBeenCalledWith(
            'https://api.github.com/repos/onemojo-jojo/giki-wallet/contributors?per_page=100',
            expect.objectContaining({
                headers: { Accept: 'application/vnd.github+json' },
            }),
        );
    });

    it('throws on rate limit responses', async () => {
        mockFetch(
            vi.fn().mockResolvedValue({
                ok: false,
                status: 403,
                json: async () => ({}),
            }),
        );

        await expect(fetchGitHubContributors('onemojo-jojo/giki-wallet')).rejects.toThrow(
            'GitHub API rate limit exceeded',
        );
    });

    it('throws when the response body is not an array', async () => {
        mockFetch(
            vi.fn().mockResolvedValue({
                ok: true,
                status: 200,
                json: async () => ({ broken: true }),
            }),
        );

        await expect(fetchGitHubContributors('onemojo-jojo/giki-wallet')).rejects.toThrow(
            'Invalid response from GitHub',
        );
    });
});