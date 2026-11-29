import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NIL_AUTH_USER_ID } from '@/shared/modules/auth/authUserIdentity';

const postMock = vi.fn();

vi.mock('@/lib/axios', () => ({
    apiClient: {
        post: (...args: unknown[]) => postMock(...args),
    },
}));

import { refreshToken, sanitizeRefreshTokenResponse } from '@/shared/modules/auth/api';

const TOKENS = {
    auth: { access_token: 'access-token', expires_at: 3600 },
} as const;

beforeEach(() => {
    postMock.mockReset();
});

describe('sanitizeRefreshTokenResponse', () => {
    it('preserves a valid legacy profile and auth tokens', () => {
        const raw = {
            ...TOKENS,
            id: '550e8400-e29b-41d4-a716-446655440000',
            name: 'Test User',
            email: 'test@example.com',
            user_type: 'STUDENT' as const,
        };

        expect(sanitizeRefreshTokenResponse(raw)).toEqual(raw);
    });

    it('strips a nil UUID profile to tokens-only', () => {
        expect(
            sanitizeRefreshTokenResponse({
                ...TOKENS,
                id: NIL_AUTH_USER_ID,
                name: '',
                email: '',
                user_type: '' as never,
            }),
        ).toEqual(TOKENS);
    });

    it('strips empty identity fields to tokens-only', () => {
        expect(
            sanitizeRefreshTokenResponse({
                ...TOKENS,
                id: 'partial-id',
                name: '',
                email: '',
                user_type: '' as never,
            }),
        ).toEqual(TOKENS);
    });

    it('keeps tokens-only wire responses unchanged', () => {
        expect(sanitizeRefreshTokenResponse({ ...TOKENS })).toEqual(TOKENS);
    });

    it('leaves auth tokens unchanged when stripping identity', () => {
        const sanitized = sanitizeRefreshTokenResponse({
            auth: { access_token: 'rotated', expires_at: 7200 },
            id: NIL_AUTH_USER_ID,
            name: 'Ghost',
            email: 'ghost@example.com',
            user_type: 'STUDENT',
        });

        expect(sanitized).toEqual({
            auth: { access_token: 'rotated', expires_at: 7200 },
        });
    });
});

describe('refreshToken API boundary (issue #41)', () => {
    it('returns sanitized data from the HTTP client response', async () => {
        postMock.mockResolvedValue({
            data: {
                auth: { access_token: 'from-server', expires_at: 1800 },
                id: NIL_AUTH_USER_ID,
                name: '',
                email: '',
                user_type: '',
            },
        });

        const data = await refreshToken();

        expect(postMock).toHaveBeenCalledWith('/auth/refresh');
        expect(data).toEqual({
            auth: { access_token: 'from-server', expires_at: 1800 },
        });
    });
});