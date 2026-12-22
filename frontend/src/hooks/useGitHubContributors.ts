import { useQuery } from '@tanstack/react-query';

export interface GitHubContributor {
    login: string;
    avatar_url: string;
    contributions: number;
    html_url: string;
}

export const DEFAULT_GITHUB_REPO = 'onemojo-jojo/giki-wallet';
export const GITHUB_REPO_PATTERN = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;

const GITHUB_API_BASE = 'https://api.github.com';
const GITHUB_PROFILE_HOST = 'github.com';
const GITHUB_AVATAR_HOST = 'avatars.githubusercontent.com';

export const isValidGitHubRepo = (repo: string): boolean => GITHUB_REPO_PATTERN.test(repo);

export const resolveGitHubRepo = (configuredRepo: unknown = import.meta.env.VITE_GITHUB_REPO): string => {
    if (configuredRepo == null || configuredRepo === '') {
        return DEFAULT_GITHUB_REPO;
    }

    if (typeof configuredRepo !== 'string') {
        throw new Error('Invalid GitHub repository configuration');
    }

    const repo = configuredRepo.trim();
    if (!repo) {
        return DEFAULT_GITHUB_REPO;
    }

    if (!isValidGitHubRepo(repo)) {
        throw new Error('Invalid GitHub repository configuration');
    }

    return repo;
};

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

const buildContributorsUrl = (repo: string): string => {
    const [owner, name] = repo.split('/');
    return `${GITHUB_API_BASE}/repos/${encodeURIComponent(owner)}/${encodeURIComponent(name)}/contributors?per_page=100`;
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

export const fetchGitHubContributors = async (
    repo: string = resolveGitHubRepo(),
): Promise<GitHubContributor[]> => {
    if (!isValidGitHubRepo(repo)) {
        throw new Error('Invalid GitHub repository configuration');
    }

    let response: Response;
    try {
        response = await fetch(buildContributorsUrl(repo), {
            headers: {
                Accept: 'application/vnd.github+json',
            },
        });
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

export const useGitHubContributors = () => {
    const configuredRepo = import.meta.env.VITE_GITHUB_REPO;

    return useQuery({
        queryKey: ['github-contributors', configuredRepo ?? DEFAULT_GITHUB_REPO],
        queryFn: () => fetchGitHubContributors(),
        staleTime: 1000 * 60 * 60,
        retry: (failureCount, error) => {
            if (error instanceof Error && error.message === 'Invalid GitHub repository configuration') {
                return false;
            }
            return failureCount < 1;
        },
        refetchOnWindowFocus: false,
    });
};
