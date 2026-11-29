import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { NIL_AUTH_USER_ID } from '@/shared/modules/auth/authUserIdentity';
import { useAuthStore, type AuthUser } from '@/shared/stores/authStore';

vi.mock('@/shared/modules/auth/api', () => ({
    signUp: vi.fn(),
    signIn: vi.fn(),
    signOut: vi.fn().mockResolvedValue(undefined),
    getMe: vi.fn(),
    verifyEmail: vi.fn(),
    refreshToken: vi.fn(),
}));

import { refreshToken } from '@/shared/modules/auth/api';

const refreshTokenMock = vi.mocked(refreshToken);

const SIGNED_IN_USER: AuthUser = {
    id: '550e8400-e29b-41d4-a716-446655440000',
    name: 'Test User',
    email: 'test@example.com',
    user_type: 'STUDENT',
};

beforeEach(() => {
    localStorage.setItem('auth_token', 'live-token');
    refreshTokenMock.mockReset();
    useAuthStore.setState({
        token: 'live-token',
        user: SIGNED_IN_USER,
        isLoading: false,
        initialized: true,
        error: null,
    });
});

afterEach(() => {
    localStorage.clear();
    vi.clearAllMocks();
});

describe('authStore refreshSession user preservation (issue #41)', () => {
    it('keeps the existing user when refresh returns a zero UUID profile', async () => {
        refreshTokenMock.mockResolvedValue({
            auth: { access_token: 'new-access', expires_at: 3600 },
            id: NIL_AUTH_USER_ID,
            name: '',
            email: '',
            user_type: '' as never,
        });

        await useAuthStore.getState().refreshSession();

        expect(useAuthStore.getState().user).toEqual(SIGNED_IN_USER);
        expect(useAuthStore.getState().token).toBe('new-access');
        expect(localStorage.getItem('auth_token')).toBe('new-access');
    });

    it('keeps the existing user when refresh returns tokens only', async () => {
        refreshTokenMock.mockResolvedValue({
            auth: { access_token: 'new-access', expires_at: 3600 },
        });

        await useAuthStore.getState().refreshSession();

        expect(useAuthStore.getState().user).toEqual(SIGNED_IN_USER);
        expect(useAuthStore.getState().initialized).toBe(true);
    });

    it('updates the profile when refresh includes a valid user', async () => {
        const updatedUser = {
            id: '660e8400-e29b-41d4-a716-446655440001',
            name: 'Updated User',
            email: 'updated@example.com',
            user_type: 'EMPLOYEE' as const,
        };

        refreshTokenMock.mockResolvedValue({
            auth: { access_token: 'new-access', expires_at: 3600 },
            ...updatedUser,
        });

        await useAuthStore.getState().refreshSession();

        expect(useAuthStore.getState().user).toMatchObject(updatedUser);
    });

    it('signs out when refresh is unauthorized', async () => {
        refreshTokenMock.mockRejectedValue({
            response: { status: 401 },
        });

        await expect(useAuthStore.getState().refreshSession()).rejects.toBeDefined();
        expect(useAuthStore.getState().user).toBeNull();
        expect(useAuthStore.getState().token).toBeNull();
    });
});