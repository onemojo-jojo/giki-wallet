import { AxiosError, type AxiosResponse, type InternalAxiosRequestConfig } from 'axios';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AppError } from '@/lib/errors';
import { obtainAccessToken } from '@/lib/sessionRefresh';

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

const obtainAccessTokenMock = vi.mocked(obtainAccessToken);

function unauthorizedResponse(config: InternalAxiosRequestConfig): AxiosResponse {
    return {
        status: 401,
        statusText: 'Unauthorized',
        data: {
            success: false,
            error: { code: 'UNAUTHORIZED', message: 'Token expired' },
            meta: { request_id: 'test-req' },
        },
        headers: {},
        config,
    };
}

function installUnauthorizedAdapter(client: typeof import('@/lib/axios').apiClient) {
    client.defaults.adapter = async (config) => {
        if (config._authRefreshAttempted) {
            return {
                status: 200,
                statusText: 'OK',
                data: { success: true, data: { ok: true } },
                headers: {},
                config,
            };
        }
        throw new AxiosError(
            'Unauthorized',
            AxiosError.ERR_BAD_REQUEST,
            config,
            undefined,
            unauthorizedResponse(config)
        );
    };
}

describe('axios token refresh queue (Issue #66)', () => {
    beforeEach(() => {
        vi.resetModules();
        obtainAccessTokenMock.mockReset();
        localStorage.setItem('auth_token', 'stale-access-token');
    });

    afterEach(() => {
        localStorage.clear();
    });

    it(
        'rejects every queued request when the refresh leader fails',
        async () => {
        let rejectRefresh!: (error: unknown) => void;
        obtainAccessTokenMock.mockImplementation(
            () =>
                new Promise((_resolve, reject) => {
                    rejectRefresh = reject;
                })
        );

        const { apiClient } = await import('@/lib/axios');
        installUnauthorizedAdapter(apiClient);

        const leader = apiClient.get('/booking/leader');
        await vi.waitFor(() => expect(obtainAccessTokenMock).toHaveBeenCalledTimes(1));

        const follower = apiClient.get('/booking/follower');
        await new Promise((resolve) => setTimeout(resolve, 0));
        expect(obtainAccessTokenMock).toHaveBeenCalledTimes(1);

        const refreshFailure = new AppError('SESSION_REFRESH_FAILED', 'Refresh failed', 503, {
            isAuthFailure: false,
        });
        rejectRefresh(refreshFailure);

        const [leaderResult, followerResult] = await Promise.allSettled([leader, follower]);

        expect(leaderResult.status).toBe('rejected');
        expect(followerResult.status).toBe('rejected');

        const refreshFailureCode = (reason: unknown): string | undefined =>
            typeof reason === 'object' && reason !== null && 'code' in reason
                ? String((reason as { code: unknown }).code)
                : undefined;

        if (leaderResult.status === 'rejected') {
            expect(refreshFailureCode(leaderResult.reason)).toBe('SESSION_REFRESH_FAILED');
        }
        if (followerResult.status === 'rejected') {
            expect(refreshFailureCode(followerResult.reason)).toBe('SESSION_REFRESH_FAILED');
        }
        },
        15_000
    );
});