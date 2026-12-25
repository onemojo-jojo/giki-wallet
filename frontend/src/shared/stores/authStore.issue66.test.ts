import { AxiosError, type InternalAxiosRequestConfig } from 'axios';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { obtainAccessToken } from '@/lib/sessionRefresh';
import { useAuthStore, type AuthUser } from '@/shared/stores/authStore';

vi.mock('@/lib/sessionRefresh', () => ({
    obtainAccessToken: vi.fn(),
}));

vi.mock('@/shared/modules/auth/api', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/shared/modules/auth/api')>();
    return {
        ...actual,
        signOut: vi.fn().mockResolvedValue(undefined),
    };
});

import '@/client/modules/wallet/store';
import '@/client/modules/transport/store';
import { useWalletModuleStore } from '@/client/modules/wallet/store';
import { useTransportStore } from '@/client/modules/transport/store';

const obtainAccessTokenMock = vi.mocked(obtainAccessToken);

const SIGNED_IN_USER: AuthUser = {
    id: 'user-1',
    name: 'Test User',
    email: 'test@example.com',
    user_type: 'STUDENT',
};

beforeEach(() => {
    localStorage.setItem('auth_token', 'live-token');
    localStorage.removeItem('refresh_token');
    obtainAccessTokenMock.mockReset();

    useAuthStore.setState({
        token: 'live-token',
        user: SIGNED_IN_USER,
        isLoading: false,
        initialized: true,
        error: null,
        authSessionGeneration: '',
        tokenAdoptedBeforeGenerationSync: false,
    });

    useWalletModuleStore.setState({
        balance: 250,
        currency: 'PKR',
        transactions: [{ id: 'tx-1' } as never],
        isDataLoading: false,
        dataError: null,
    });

    useTransportStore.setState({
        myTickets: [{ ticket_id: 't-1' } as never],
        ticketsLoaded: true,
        ticketsLoading: false,
        ticketsError: null,
    });
});

afterEach(() => {
    localStorage.clear();
});

describe('authStore refreshSession sign-out policy (Issue #66)', () => {
    it('keeps the user signed in when refresh fails with HTTP 500', async () => {
        const refreshConfig = {
            url: '/auth/refresh',
            headers: {},
        } as InternalAxiosRequestConfig;
        const axiosError = new AxiosError(
            'Server Error',
            AxiosError.ERR_BAD_RESPONSE,
            refreshConfig,
            undefined,
            {
                status: 500,
                statusText: 'Internal Server Error',
                data: {},
                headers: {},
                config: refreshConfig,
            }
        );
        obtainAccessTokenMock.mockRejectedValue(axiosError);

        await expect(useAuthStore.getState().refreshSession('stale-token')).rejects.toBeDefined();

        const state = useAuthStore.getState();
        expect(state.token).toBe('live-token');
        expect(state.user?.id).toBe('user-1');
        expect(localStorage.getItem('auth_token')).toBe('live-token');
    });

    it('keeps the user signed in when refresh fails with a network error', async () => {
        const networkError = new AxiosError('Network Error', AxiosError.ERR_NETWORK);
        obtainAccessTokenMock.mockRejectedValue(networkError);

        await expect(useAuthStore.getState().refreshSession('stale-token')).rejects.toBeDefined();

        expect(useAuthStore.getState().token).toBe('live-token');
        expect(useAuthStore.getState().user).not.toBeNull();
    });

    it('signs the user out when `/auth/refresh` returns HTTP 401', async () => {
        const refreshConfig = {
            url: '/auth/refresh',
            headers: {},
        } as InternalAxiosRequestConfig;
        const refreshUnauthorized = new AxiosError(
            'Unauthorized',
            AxiosError.ERR_BAD_REQUEST,
            refreshConfig,
            undefined,
            {
                status: 401,
                statusText: 'Unauthorized',
                data: { success: false, error: { code: 'INVALID_REFRESH_TOKEN', message: 'Invalid refresh token' } },
                headers: {},
                config: refreshConfig,
            }
        );
        obtainAccessTokenMock.mockRejectedValue(refreshUnauthorized);

        await expect(useAuthStore.getState().refreshSession('stale-token')).rejects.toBeDefined();

        const state = useAuthStore.getState();
        expect(state.token).toBeNull();
        expect(state.user).toBeNull();
        expect(localStorage.getItem('auth_token')).toBeNull();
    });
});

describe('authStore signOut user-scoped reset (Issue #66)', () => {
    it('synchronously clears wallet and transport state', () => {
        useAuthStore.getState().signOut();

        expect(useWalletModuleStore.getState().balance).toBe(0);
        expect(useWalletModuleStore.getState().transactions).toEqual([]);
        expect(useTransportStore.getState().myTickets).toEqual([]);
        expect(useAuthStore.getState().token).toBeNull();
    });
});