import { useQuery } from '@tanstack/react-query';

export interface GitHubContributor {
    login: string;
    avatar_url: string;
    contributions: number;
    html_url: string;
}

const DEFAULT_REPO = 'onemojo-jojo/giki-wallet';
const GITHUB_API = 'https://api.github.com';

export const getGitHubRepoPath = (): string => {
    const repo = import.meta.env.VITE_GITHUB_REPO;
    if (typeof repo === 'string' && repo.trim()) {
        return repo.trim();
    }
    return DEFAULT_REPO;
};

const isGitHubContributor = (value: unknown): value is GitHubContributor => {
    if (!value || typeof value !== 'object') {
        return false;
    }
    const entry = value as Record<string, unknown>;
    return (
        typeof entry.login === 'string' &&
        typeof entry.avatar_url === 'string' &&
        typeof entry.html_url === 'string' &&
        typeof entry.contributions === 'number' &&
        Number.isFinite(entry.contributions)
    );
};

export const fetchGitHubContributors = async (
    repo: string = getGitHubRepoPath(),
): Promise<GitHubContributor[]> => {
    const response = await fetch(
        `${GITHUB_API}/repos/${repo}/contributors?per_page=100`,
        {
            headers: {
                Accept: 'application/vnd.github+json',
            },
        },
    );

    if (response.status === 404) {
        throw new Error('Repository not found');
    }

    if (response.status === 403) {
        throw new Error('GitHub API rate limit exceeded. Please try again later.');
    }

    if (!response.ok) {
        throw new Error('Failed to fetch contributors');
    }

    let data: unknown;
    try {
        data = await response.json();
    } catch {
        throw new Error('Invalid response from GitHub');
    }

    if (!Array.isArray(data)) {
        throw new Error('Invalid response from GitHub');
    }

    return data.filter(isGitHubContributor);
};

export const useGitHubContributors = () => {
    const repo = getGitHubRepoPath();

    return useQuery({
        queryKey: ['github-contributors', repo],
        queryFn: () => fetchGitHubContributors(repo),
        staleTime: 1000 * 60 * 60,
    });
};
