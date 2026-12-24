import { useQuery } from '@tanstack/react-query';

export interface GitHubContributor {
    login: string;
    avatar_url: string;
    contributions: number;
    html_url: string;
}

// Nginx serves this from a shared cache so visitors do not use up GitHub's per-IP limit.
export const CONTRIBUTORS_URL = '/gh/contributors';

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

const githubErrorMessage = (status: number): string => {
    if (status === 404) {
        return 'GitHub repository not found';
    }

    if (status === 403) {
        return 'GitHub API rate limit exceeded or access denied';
    }

    if (status === 401) {
        return 'GitHub API request was unauthorized';
    }

    return `Failed to fetch contributors (HTTP ${status})`;
};

export const fetchGitHubContributors = async (): Promise<GitHubContributor[]> => {
    let response: Response;
    try {
        response = await fetch(CONTRIBUTORS_URL);
    } catch {
        throw new Error('Unable to reach GitHub');
    }

    if (response.status === 204) {
        return [];
    }

    if (!response.ok) {
        throw new Error(githubErrorMessage(response.status));
    }

    let data: unknown;
    try {
        data = await response.json();
    } catch {
        throw new Error('Invalid response from GitHub');
    }

    return parseGitHubContributors(data);
};

export const useGitHubContributors = () =>
    useQuery({
        queryKey: ['github-contributors'],
        queryFn: fetchGitHubContributors,
        staleTime: 1000 * 60 * 60,
        retry: 1,
        refetchOnWindowFocus: false,
    });
