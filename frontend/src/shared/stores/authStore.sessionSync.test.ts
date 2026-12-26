import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
    AUTH_SESSION_GENERATION_STORAGE_KEY,
    bumpAuthSessionGeneration,
} from '@/shared/session/authSessionGeneration';
import type { AuthResponse } from '@/shared/modules/auth/api';
import { useAuthStore, type AuthUser } from '@/shared/stores/authStore';

const getMe = vi.fn<() => Promise<AuthResponse>>();

vi.mock('@/shared/session/userScopedStoreRegistry', () => ({
    resetAllSync: vi.fn(),
}));

vi.mock('@/shared/modules/auth/api', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/shared/modules/auth/api')>();
    return {
        ...actual,
        getMe: (...args: Parameters<typeof actual.getMe>) => getMe(...args),
        signOut: vi.fn().mockResolvedValue(undefined),
    };
});

vi.mock('@/lib/sessionRefresh', () => ({
    obtainAccessToken: vi.fn(),
}));

const USER_A: AuthUser = {
    id: 'user-a',
    name: 'User A',
    email: 'a@test.com',
    user_type: 'STUDENT',
};

const USER_B: AuthUser = {
    id: 'user-b',
    name: 'User B',
    email: 'b@test.com',
    user_type: 'STUDENT',
};

function authResponseFromUser(user: AuthUser): AuthResponse {
    return {
        id: user.id,
        name: user.name,
        email: user.email,
        phone_number: user.phone_number ?? undefined,
        user_type: user.user_type,
    };
}

beforeEach(() => {
    localStorage.clear();
    getMe.mockReset();
    useAuthStore.setState({
        token: null,
        user: null,
        isLoading: false,
        initialized: false,
        error: null,
        authSessionGeneration: '',
        tokenAdoptedBeforeGenerationSync: false,
    });
});

afterEach(() => {
    localStorage.clear();
});

describe('authStore cross-tab session sync', () => {
    it('sign-out while loadMe() is pending does not restore user', async () => {
        localStorage.setItem('auth_token', 'token-a');
        localStorage.setItem(AUTH_SESSION_GENERATION_STORAGE_KEY, 'gen-signout');
        useAuthStore.setState({
            token: 'token-a',
            authSessionGeneration: 'gen-signout',
            initialized: false,
        });

        let resolveGetMe: (value: AuthResponse) => void = () => {};
        getMe.mockImplementation(
            () =>
                new Promise((resolve) => {
                    resolveGetMe = resolve;
                })
        );

        const loadPromise = useAuthStore.getState().loadMe();

        localStorage.removeItem('auth_token');
        bumpAuthSessionGeneration();
        useAuthStore.getState().syncAuthTokenFromStorage();

        resolveGetMe(authResponseFromUser(USER_A));
        await loadPromise;

        const state = useAuthStore.getState();
        expect(state.user).toBeNull();
        expect(state.token).toBeNull();
        expect(state.initialized).toBe(true);
    });

    it('account switch while loadMe() is pending does not restore previous user', async () => {
        localStorage.setItem('auth_token', 'token-a');
        localStorage.setItem(AUTH_SESSION_GENERATION_STORAGE_KEY, 'gen-a');
        useAuthStore.setState({
            token: 'token-a',
            user: USER_A,
            authSessionGeneration: 'gen-a',
            initialized: true,
        });

        let resolveGetMe: (value: AuthResponse) => void = () => {};
        getMe.mockImplementationOnce(
            () =>
                new Promise((resolve) => {
                    resolveGetMe = resolve;
                })
        );

        const loadPromise = useAuthStore.getState().loadMe();

        localStorage.setItem(AUTH_SESSION_GENERATION_STORAGE_KEY, 'gen-b');
        localStorage.setItem('auth_token', 'token-b');

        resolveGetMe(authResponseFromUser(USER_A));
        await loadPromise;

        expect(useAuthStore.getState().user?.id).toBe('user-a');

        getMe.mockResolvedValue(authResponseFromUser(USER_B));
        useAuthStore.setState({
            authSessionGeneration: 'gen-b',
            token: 'token-b',
            user: null,
            initialized: false,
        });
        await useAuthStore.getState().loadMe();

        const state = useAuthStore.getState();
        expect(state.user?.id).toBe('user-b');
        expect(state.token).toBe('token-b');
        expect(state.initialized).toBe(true);
    });

    it('token-before-generation ordering eventually loads new account', async () => {
        localStorage.setItem(AUTH_SESSION_GENERATION_STORAGE_KEY, 'gen-a');
        localStorage.setItem('auth_token', 'token-new');
        useAuthStore.setState({
            token: 'token-old',
            user: USER_A,
            authSessionGeneration: 'gen-a',
            initialized: true,
        });

        getMe.mockResolvedValue(authResponseFromUser(USER_B));

        useAuthStore.getState().syncAuthTokenFromStorage();
        expect(useAuthStore.getState().token).toBe('token-new');
        expect(useAuthStore.getState().user?.id).toBe('user-a');

        localStorage.setItem(AUTH_SESSION_GENERATION_STORAGE_KEY, 'gen-b');
        useAuthStore.getState().syncAuthTokenFromStorage();

        await vi.waitFor(() => {
            expect(useAuthStore.getState().user?.id).toBe('user-b');
        });
        expect(useAuthStore.getState().initialized).toBe(true);
        expect(getMe).toHaveBeenCalledTimes(1);
    });
});