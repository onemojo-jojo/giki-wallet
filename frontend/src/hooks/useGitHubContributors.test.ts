import type { AxiosAdapter } from 'axios';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '@/lib/axios';
import {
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
    const originalAdapter = apiClient.defaults.adapter;

    // Replaces only the network, so the real API client still unwraps the response.
    const respondWith = (data: unknown) => {
        const adapter = vi.fn<AxiosAdapter>(async (config) => ({
            data: { success: true, data, meta: { request_id: 'test' } },
            status: 200,
            statusText: 'OK',
            headers: { 'content-type': 'application/json' },
            config,
        }));
        apiClient.defaults.adapter = adapter;
        return adapter;
    };

    afterEach(() => {
        apiClient.defaults.adapter = originalAdapter;
    });

    it('reads contributors from the backend, never from GitHub directly', async () => {
        const adapter = respondWith([validContributor]);

        await expect(fetchGitHubContributors()).resolves.toEqual([validContributor]);

        expect(adapter).toHaveBeenCalledTimes(1);
        const config = adapter.mock.calls[0][0];
        expect(config.url).toBe('/github/contributors');
        expect(config.baseURL).toBe(apiClient.defaults.baseURL);
        expect(config.baseURL).not.toContain('github.com');
    });

    it('accepts an empty contributor list', async () => {
        respondWith([]);
        await expect(fetchGitHubContributors()).resolves.toEqual([]);
    });

    it('rejects malformed contributor data', async () => {
        respondWith({ message: 'nope' });
        await expect(fetchGitHubContributors()).rejects.toThrow('Invalid response from GitHub');

        respondWith([{ ...validContributor, avatar_url: 'https://evil.example/avatar.png' }]);
        await expect(fetchGitHubContributors()).rejects.toThrow('Invalid contributor data from GitHub');
    });
});
