import { act, render } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import type { AuthResponse } from '@/shared/modules/auth/api';
import { AUTH_SESSION_GENERATION_STORAGE_KEY } from '@/shared/session/authSessionGeneration';
import { useAuthStore } from '@/shared/stores/authStore';
import App from './App';

const getMe = vi.fn<() => Promise<AuthResponse>>();

vi.mock('@/shared/modules/auth/api', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/shared/modules/auth/api')>()),
    getMe: () => getMe(),
}));

vi.mock('react-router-dom', async (importOriginal) => ({
    ...(await importOriginal<typeof import('react-router-dom')>()),
    RouterProvider: () => null,
}));

const profile = (id: string): AuthResponse => ({ id, name: id, email: id, user_type: 'STUDENT' });

/** The browser fires `storage` only in the tabs that did not make the change. */
function changeInAnotherTab(key: string, newValue: string) {
    localStorage.setItem(key, newValue);
    act(() => {
        window.dispatchEvent(new StorageEvent('storage', { key, newValue }));
    });
}

beforeEach(async () => {
    localStorage.setItem(AUTH_SESSION_GENERATION_STORAGE_KEY, 'session-a');
    localStorage.setItem('auth_token', 'token-a');
    useAuthStore.setState({ token: 'token-a', user: null, initialized: false, authSessionGeneration: 'session-a' });
    getMe.mockResolvedValue(profile('user-a'));
    render(<App />);
    await vi.waitFor(() => expect(useAuthStore.getState().user?.id).toBe('user-a'));
});

afterEach(() => {
    localStorage.clear();
});

it('adopts a token refreshed in another tab from the storage event alone', () => {
    changeInAnotherTab('auth_token', 'token-a-refreshed');

    expect(useAuthStore.getState()).toMatchObject({ token: 'token-a-refreshed', user: { id: 'user-a' } });
});

it('switches the displayed account when another tab signs in as someone else', async () => {
    getMe.mockResolvedValue(profile('user-b'));

    changeInAnotherTab(AUTH_SESSION_GENERATION_STORAGE_KEY, 'session-b');
    changeInAnotherTab('auth_token', 'token-b');

    await vi.waitFor(() =>
        expect(useAuthStore.getState()).toMatchObject({ token: 'token-b', user: { id: 'user-b' } })
    );
});
