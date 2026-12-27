import { useQuery } from '@tanstack/react-query';
import { apiClient } from '@/lib/axios';

export interface GitHubContributor {
    login: string;
    avatar_url: string;
    contributions: number;
    html_url: string;
}

const GITHUB_PROFILE_HOST = 'github.com';
const GITHUB_AVATAR_HOST = 'avatars.githubusercontent.com';

export const isHttpsUrlOnHost = (value: unknown, expectedHost: string): value is string => {
    if (typeof value !== 'string' || value.trim() === '') {
        return false;
    }

    try {
        const url = new URL(value);
        return (
            url.protocol === 'https:' &&
            url.hostname === expectedHost &&
            url.port === '' &&
            url.username === '' &&
            url.password === ''
        );
    } catch {
        return false;
    }
};

export const isGitHubProfileUrl = (value: unknown): value is string =>
    isHttpsUrlOnHost(value, GITHUB_PROFILE_HOST);

export const isGitHubAvatarUrl = (value: unknown): value is string =>
    isHttpsUrlOnHost(value, GITHUB_AVATAR_HOST);

const isNonNegativeFiniteNumber = (value: unknown): value is number =>
    typeof value === 'number' && Number.isFinite(value) && value >= 0;

export const parseGitHubContributor = (value: unknown): GitHubContributor => {
    if (!value || typeof value !== 'object' || Array.isArray(value)) {
        throw new Error('Invalid contributor data from GitHub');
    }

    const entry = value as Record<string, unknown>;

    if (typeof entry.login !== 'string' || entry.login.trim() === '') {
        throw new Error('Invalid contributor data from GitHub');
    }

    if (!isNonNegativeFiniteNumber(entry.contributions)) {
        throw new Error('Invalid contributor data from GitHub');
    }

    if (!isGitHubProfileUrl(entry.html_url)) {
        throw new Error('Invalid contributor data from GitHub');
    }

    if (!isGitHubAvatarUrl(entry.avatar_url)) {
        throw new Error('Invalid contributor data from GitHub');
    }

    return {
        login: entry.login,
        avatar_url: entry.avatar_url,
        contributions: entry.contributions,
        html_url: entry.html_url,
    };
};

export const parseGitHubContributors = (value: unknown): GitHubContributor[] => {
    if (!Array.isArray(value)) {
        throw new Error('Invalid response from GitHub');
    }

    return value.map(parseGitHubContributor);
};

// The backend shares one cached list, so visitors do not use up GitHub's per-IP limit.
export const fetchGitHubContributors = async (): Promise<GitHubContributor[]> => {
    const response = await apiClient.get<unknown>('/github/contributors');
    return parseGitHubContributors(response.data);
};

export const useGitHubContributors = () =>
    useQuery({
        queryKey: ['github-contributors'],
        queryFn: fetchGitHubContributors,
        staleTime: 1000 * 60 * 60,
        retry: 1,
        refetchOnWindowFocus: false,
    });
