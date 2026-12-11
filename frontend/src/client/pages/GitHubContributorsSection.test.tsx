import { fireEvent, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { GitHubContributorsSection } from './GitHubContributorsSection';
import { renderWithQueryClient } from '@/test/renderWithQueryClient';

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

describe('GitHubContributorsSection', () => {
    afterEach(() => {
        vi.unstubAllGlobals();
    });

    it('renders contributor avatar, username, count, and profile link', async () => {
        vi.stubGlobal(
            'fetch',
            vi.fn().mockResolvedValue(jsonResponse(contributorFixture)),
        );

        renderWithQueryClient(<GitHubContributorsSection />);

        expect(screen.getByText('Loading contributors...')).toBeInTheDocument();

        await waitFor(() => {
            expect(screen.getByText('alice')).toBeInTheDocument();
        });

        expect(screen.getByText('7 contributions')).toBeInTheDocument();
        expect(screen.getByRole('link', { name: /alice/i })).toHaveAttribute(
            'href',
            'https://github.com/alice',
        );
        expect(screen.getByAltText("alice's GitHub avatar")).toHaveAttribute(
            'src',
            contributorFixture[0].avatar_url,
        );
    });

    it('shows a loading state while the request is in flight', async () => {
        let resolveFetch: (value: Response) => void = () => undefined;
        const pending = new Promise<Response>((resolve) => {
            resolveFetch = resolve;
        });

        vi.stubGlobal('fetch', vi.fn().mockReturnValue(pending));

        renderWithQueryClient(<GitHubContributorsSection />);

        expect(screen.getByText('Loading contributors...')).toBeInTheDocument();

        resolveFetch(jsonResponse(contributorFixture));

        await waitFor(() => {
            expect(screen.getByText('alice')).toBeInTheDocument();
        });
    });

    it('shows an error state with retry when the API fails', async () => {
        const fetchMock = vi
            .fn()
            .mockResolvedValueOnce(jsonResponse({}, 403))
            .mockResolvedValueOnce(jsonResponse(contributorFixture));

        vi.stubGlobal('fetch', fetchMock);

        renderWithQueryClient(<GitHubContributorsSection />);

        await waitFor(() => {
            expect(screen.getByText(/rate limit exceeded/i)).toBeInTheDocument();
        });

        fireEvent.click(screen.getByRole('button', { name: 'Try Again' }));

        await waitFor(() => {
            expect(screen.getByText('alice')).toBeInTheDocument();
        });

        expect(fetchMock).toHaveBeenCalledTimes(2);
    });

    it('shows an empty state when GitHub returns no contributors', async () => {
        vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse([])));

        renderWithQueryClient(<GitHubContributorsSection />);

        await waitFor(() => {
            expect(screen.getByText(/No GitHub contributors to show yet/i)).toBeInTheDocument();
        });
    });
});