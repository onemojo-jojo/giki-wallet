import { useEffect } from 'react';
import { act, render, waitFor } from '@testing-library/react';
import { AxiosError, type InternalAxiosRequestConfig } from 'axios';
import { createMemoryRouter, RouterProvider } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';

// Uses the real auth store, Axios interceptors and route guards. Only HTTP is replaced.
const ADMIN = { id: 'admin-1', name: 'Ada Admin', email: 'ada@example.com', user_type: 'SUPER_ADMIN' };
const STUDENT = { id: 'student-1', name: 'Sam Student', email: 'sam@example.com', user_type: 'STUDENT' };
const OTHER = { id: 'student-2', name: 'Other Student', email: 'other@example.com', user_type: 'STUDENT' };

type Reply = { status: number; data?: unknown; code?: string };
type Handler = (accessToken: string) => Reply | Promise<Reply>;

function deferred<T>() {
    let resolve!: (value: T) => void;
    const promise = new Promise<T>((r) => { resolve = r; });
    return { promise, resolve };
}

const unauthorized: Reply = { status: 401, code: 'INVALID_TOKEN' };
const refreshRejected: Reply = { status: 401, code: 'INVALID_REFRESH_TOKEN' };
const renewed: Reply = { status: 200, data: { auth: { access_token: 'renewed', expires_at: 3600 } } };

async function loadAuth(handlers: Record<string, Handler>) {
    const { apiClient } = await import('@/lib/axios');
    const { useAuthStore } = await import('@/shared/stores/authStore');
    const requests: string[] = [];

    apiClient.defaults.adapter = async (config: InternalAxiosRequestConfig) => {
        const url = config.url ?? '';
        const accessToken = String(config.headers.Authorization ?? '').replace('Bearer ', '');
        requests.push(`${url} ${accessToken}`);

        const { status, data, code = 'TEST_ERROR' } = await (handlers[url] ?? (() => ({ status: 200 })))(accessToken);
        const success = status < 400;
        const response = {
            status,
            statusText: '',
            headers: {},
            config,
            data: success ? { success, data } : { success, error: { code, message: 'Test error' } },
        };
        if (!success) {
            throw new AxiosError('Request failed', 'ERR_TEST', config, null, response);
        }
        return response;
    };

    return { useAuthStore, requests };
}

async function renderAt(path: string, useAuthStore: Awaited<ReturnType<typeof loadAuth>>['useAuthStore']) {
    const { AdminProtectedRoute } = await import('@/admin/components/AdminProtectedRoute');
    const { RequireAuth } = await import('@/shared/modules/auth/components/RequireAuth');
    const router = createMemoryRouter(
        [
            { element: <AdminProtectedRoute />, children: [{ path: '/admin', element: 'admin page' }] },
            { element: <RequireAuth />, children: [{ path: '/transport', element: 'student page' }] },
            { path: '/admin/signin', element: 'admin sign-in' },
            { path: '/auth/sign-in', element: 'student sign-in' },
        ],
        { initialEntries: [path] }
    );

    // Same startup gate as App.tsx.
    function App() {
        const { loadMe, initialized } = useAuthStore();
        useEffect(() => {
            void loadMe();
        }, [loadMe]);
        return initialized ? <RouterProvider router={router} /> : <>starting</>;
    }

    const { container } = render(<App />);
    return { container, router };
}

beforeEach(() => {
    vi.resetModules();
    localStorage.clear();
    for (const method of ['log', 'warn', 'error'] as const) {
        vi.spyOn(console, method).mockImplementation(() => {});
    }
});

describe.each([
    { role: 'admin', user: ADMIN, path: '/admin', page: 'admin page', signIn: 'admin sign-in' },
    { role: 'student', user: STUDENT, path: '/transport', page: 'student page', signIn: 'student sign-in' },
])('startup as $role with an expired access token', ({ user, path, page, signIn }) => {
    beforeEach(() => localStorage.setItem('auth_token', 'expired'));

    it('waits for the delayed profile and keeps the renewed token', async () => {
        const profile = deferred<Reply>();
        const { useAuthStore, requests } = await loadAuth({
            '/auth/refresh': () => renewed,
            '/auth/me': (token) => (token === 'renewed' ? profile.promise : unauthorized),
        });
        const { container, router } = await renderAt(path, useAuthStore);

        await waitFor(() => expect(requests).toContain('/auth/me renewed'));
        expect(useAuthStore.getState().token).toBe('renewed');
        expect(useAuthStore.getState().initialized).toBe(false);
        expect(container).toHaveTextContent('starting');

        await act(async () => profile.resolve({ status: 200, data: user }));

        await waitFor(() => expect(container).toHaveTextContent(page));
        expect(router.state.location.pathname).toBe(path);
        expect(useAuthStore.getState().user).toMatchObject(user);
        expect(useAuthStore.getState().token).toBe('renewed');
        expect(localStorage.getItem('auth_token')).toBe('renewed');
    });

    it('uses the retried profile without requesting it again', async () => {
        let profileSent = false;
        const { useAuthStore, requests } = await loadAuth({
            '/auth/refresh': () => renewed,
            '/auth/me': (token) => {
                if (token !== 'renewed') return unauthorized;
                if (profileSent) return { status: 503 };
                profileSent = true;
                return { status: 200, data: user };
            },
        });
        const { container, router } = await renderAt(path, useAuthStore);

        await waitFor(() => expect(useAuthStore.getState().initialized).toBe(true));

        expect(requests).toEqual(['/auth/me expired', '/auth/refresh expired', '/auth/me renewed']);
        expect(container).toHaveTextContent(page);
        expect(router.state.location.pathname).toBe(path);
        expect(useAuthStore.getState().user).toMatchObject(user);
        expect(useAuthStore.getState().token).toBe('renewed');
        expect(localStorage.getItem('auth_token')).toBe('renewed');
    });

    it('finishes startup and keeps the renewed token if the profile retry fails', async () => {
        const profile = deferred<Reply>();
        const { useAuthStore, requests } = await loadAuth({
            '/auth/refresh': () => renewed,
            '/auth/me': (token) => (token === 'renewed' ? profile.promise : unauthorized),
        });
        const { container } = await renderAt(path, useAuthStore);

        await waitFor(() => expect(requests).toContain('/auth/me renewed'));
        expect(container).toHaveTextContent('starting');

        await act(async () => profile.resolve({ status: 503 }));

        await waitFor(() => expect(container).toHaveTextContent(signIn));
        expect(useAuthStore.getState().user).toBeNull();
        expect(useAuthStore.getState().token).toBe('renewed');
        expect(localStorage.getItem('auth_token')).toBe('renewed');
    });

    it('signs out if the refresh is rejected', async () => {
        const { useAuthStore } = await loadAuth({
            '/auth/refresh': () => refreshRejected,
            '/auth/me': () => unauthorized,
        });
        const { container } = await renderAt(path, useAuthStore);

        await waitFor(() => expect(container).toHaveTextContent(signIn));
        expect(useAuthStore.getState()).toMatchObject({ user: null, token: null });
        expect(localStorage.getItem('auth_token')).toBeNull();
    });
});

describe('refreshSession', () => {
    it('renews the token without changing the signed-in profile', async () => {
        localStorage.setItem('auth_token', 'current');
        const { useAuthStore } = await loadAuth({
            '/auth/refresh': () => renewed,
            '/auth/me': () => ({ status: 200, data: STUDENT }),
        });
        await useAuthStore.getState().loadMe();

        await useAuthStore.getState().refreshSession();

        expect(useAuthStore.getState()).toMatchObject({ user: STUDENT, token: 'renewed', initialized: true });
        expect(localStorage.getItem('auth_token')).toBe('renewed');
    });
});

describe('loadMe with a late profile response', () => {
    async function startLoading(handlers: Record<string, Handler> = {}) {
        localStorage.setItem('auth_token', 'student-token');
        const late = deferred<Reply>();
        const auth = await loadAuth({
            ...handlers,
            '/auth/me': (token) => (token === 'student-token' ? late.promise : { status: 200, data: OTHER }),
        });
        const loading = auth.useAuthStore.getState().loadMe();
        await waitFor(() => expect(auth.requests).toContain('/auth/me student-token'));
        return { ...auth, finish: async () => { late.resolve({ status: 200, data: STUDENT }); await loading; } };
    }

    it('does not restore a user who has signed out', async () => {
        const { useAuthStore, finish } = await startLoading();

        useAuthStore.getState().signOut();
        await finish();

        expect(useAuthStore.getState()).toMatchObject({ user: null, token: null, initialized: true });
    });

    it('loads the profile of the account that another tab signed in to', async () => {
        const { useAuthStore, finish } = await startLoading();

        localStorage.setItem('auth_token', 'other-token');
        await finish();

        expect(useAuthStore.getState()).toMatchObject({ user: OTHER, token: 'other-token', initialized: true });
    });

    it('keeps the account that signed in while the previous profile was loading', async () => {
        const { useAuthStore, finish } = await startLoading({
            '/auth/signin': () => ({
                status: 200,
                data: { ...OTHER, auth: { access_token: 'other-token', expires_at: 3600 } },
            }),
        });

        useAuthStore.getState().signOut();
        await useAuthStore.getState().login({ email: OTHER.email, password: 'test', turnstile_token: 'test' });
        await finish();

        expect(useAuthStore.getState()).toMatchObject({ user: OTHER, token: 'other-token', initialized: true });
        expect(localStorage.getItem('auth_token')).toBe('other-token');
    });

    it('does not restore a user who signed out during the retry after a refresh', async () => {
        localStorage.setItem('auth_token', 'expired');
        const retry = deferred<Reply>();
        const { useAuthStore, requests } = await loadAuth({
            '/auth/refresh': () => renewed,
            '/auth/me': (token) => (token === 'renewed' ? retry.promise : unauthorized),
        });
        const loading = useAuthStore.getState().loadMe();
        await waitFor(() => expect(requests).toContain('/auth/me renewed'));

        useAuthStore.getState().signOut();
        retry.resolve({ status: 200, data: STUDENT });
        await loading;

        expect(useAuthStore.getState()).toMatchObject({ user: null, token: null, initialized: true });
        expect(localStorage.getItem('auth_token')).toBeNull();
        expect(requests.filter((request) => request.startsWith('/auth/me'))).toHaveLength(2);
    });
});
