import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/react';
import type { ReactElement } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { GitHubContributorsSection } from './GitHubContributorsSection';

const contributorFixture = [
    {
        login: 'alice',
        avatar_url: 'https://avatars.githubusercontent.com/u/1?v=4',
        contributions: 7,
        html_url: 'https://github.com/alice',
    },
];

const jsonResponse = (body: unknown, status = 200) =>
    ({
        ok: status >= 200 && status < 300,
        status,
        json: async () => body,
    }) as Response;

const renderSection = (ui: ReactElement = <GitHubContributorsSection />) => {
    const queryClient = new QueryClient({
        defaultOptions: {
            queries: {
                retry: false,
            },
        },
    });

    return render(<QueryClientProvider client={queryClient}>{ui}</QueryClientProvider>);
};

describe('GitHubContributorsSection', () => {
    afterEach(() => {
        cleanup();
        vi.unstubAllGlobals();
        vi.unstubAllEnvs();
    });

    it('shows a loading state while contributors are requested', async () => {
        let resolveFetch: (value: Response) => void = () => undefined;
        const pending = new Promise<Response>((resolve) => {
            resolveFetch = resolve;
        });

        vi.stubGlobal('fetch', vi.fn().mockReturnValue(pending));

        const view = renderSection();

        expect(view.getByRole('status').textContent).toMatch(/Loading contributors/);

        resolveFetch(jsonResponse(contributorFixture));

        await waitFor(() => {
            expect(view.getByText('alice')).toBeTruthy();
        });
    });

    it('renders contributor avatar, username, count, and profile link', async () => {
        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(contributorFixture)));

        const view = renderSection();

        await waitFor(() => {
            expect(view.getByText('alice')).toBeTruthy();
        });

        expect(view.getByText('7 contributions')).toBeTruthy();
        const profileLink = view.getByRole('link', { name: /alice/i });
        expect(profileLink.getAttribute('href')).toBe('https://github.com/alice');
        expect(profileLink.getAttribute('target')).toBe('_blank');
        expect(profileLink.getAttribute('rel')).toBe('noopener noreferrer');
        expect(view.getByAltText("alice's GitHub avatar").getAttribute('src')).toBe(
            contributorFixture[0].avatar_url,
        );
    });

    it('shows an error state when the GitHub API fails', async () => {
        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({}, 403)));

        const view = renderSection();

        await waitFor(() => {
            expect(view.getByText(/rate limit exceeded or access denied/i)).toBeTruthy();
        }, { timeout: 4000 });
        expect(view.getByRole('button', { name: 'Try Again' })).toBeTruthy();
    });

    it('shows an error state for invalid repository configuration', async () => {
        vi.stubEnv('VITE_GITHUB_REPO', 'not a repo');
        const fetchMock = vi.fn();
        vi.stubGlobal('fetch', fetchMock);

        const view = renderSection();

        await waitFor(() => {
            expect(view.getByText('Invalid GitHub repository configuration')).toBeTruthy();
        }, { timeout: 4000 });
        expect(fetchMock).not.toHaveBeenCalled();
    });

    it('shows an empty state when GitHub returns no contributors', async () => {
        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse([])));

        const view = renderSection();

        await waitFor(() => {
            expect(view.getByText(/No GitHub contributors to show yet/i)).toBeTruthy();
        });
    });

    it('keeps the section usable when an avatar fails to load', async () => {
        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(contributorFixture)));

        const view = renderSection();

        await waitFor(() => {
            expect(view.getByAltText("alice's GitHub avatar")).toBeTruthy();
        });

        fireEvent.error(view.getByAltText("alice's GitHub avatar"));

        expect(view.queryByAltText("alice's GitHub avatar")).toBeNull();
        expect(view.getByText('alice')).toBeTruthy();
        expect(view.getByRole('link', { name: /alice/i })).toBeTruthy();
    });
});
