import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/react';
import { AxiosError, type AxiosResponse } from 'axios';
import type { ReactElement } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '@/lib/axios';
import { GitHubContributorsSection } from './GitHubContributorsSection';

const contributorFixture = [
    {
        login: 'alice',
        avatar_url: 'https://avatars.githubusercontent.com/u/1?v=4',
        contributions: 7,
        html_url: 'https://github.com/alice',
    },
];

// Replaces only the network, so the real API client still handles the response.
const respondWith = (status: number, data: unknown, ready: Promise<void> = Promise.resolve()) => {
    apiClient.defaults.adapter = async (config) => {
        await ready;
        const response: AxiosResponse = {
            data,
            status,
            statusText: '',
            headers: { 'content-type': 'application/json' },
            config,
        };
        if (status >= 400) {
            throw new AxiosError('failed', AxiosError.ERR_BAD_RESPONSE, config, null, response);
        }
        return response;
    };
};

const respondWithContributors = (contributors: unknown, ready?: Promise<void>) =>
    respondWith(200, { success: true, data: contributors, meta: { request_id: 'test' } }, ready);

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
    const originalAdapter = apiClient.defaults.adapter;

    afterEach(() => {
        cleanup();
        apiClient.defaults.adapter = originalAdapter;
        vi.restoreAllMocks();
    });

    it('shows a loading state while contributors are requested', async () => {
        let answer: () => void = () => undefined;
        respondWithContributors(
            contributorFixture,
            new Promise<void>((resolve) => {
                answer = resolve;
            }),
        );

        const view = renderSection();

        expect(view.getByRole('status').textContent).toMatch(/Loading contributors/);

        answer();

        await waitFor(() => {
            expect(view.getByText('alice')).toBeTruthy();
        });
    });

    it('renders contributor avatar, username, count, and profile link', async () => {
        respondWithContributors(contributorFixture);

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

    it('shows an error state when the backend has no contributors to serve', async () => {
        vi.spyOn(console, 'error').mockImplementation(() => undefined);
        respondWith(502, {
            success: false,
            error: { code: 'GITHUB_UNAVAILABLE', message: 'unavailable' },
            meta: { request_id: 'test' },
        });

        const view = renderSection();

        await waitFor(() => {
            expect(view.getByText(/contributors are unavailable right now/i)).toBeTruthy();
        }, { timeout: 4000 });
        expect(view.getByRole('button', { name: 'Try Again' })).toBeTruthy();
    });

    it('shows an empty state when GitHub returns no contributors', async () => {
        respondWithContributors([]);

        const view = renderSection();

        await waitFor(() => {
            expect(view.getByText(/No GitHub contributors to show yet/i)).toBeTruthy();
        });
    });

    it('keeps the section usable when an avatar fails to load', async () => {
        respondWithContributors(contributorFixture);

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
