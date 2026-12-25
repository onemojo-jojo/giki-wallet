import { create } from 'zustand';
import { getErrorMessage, isRefreshUnauthorized, normalizeRefreshFailure } from '@/lib/errors';
import { obtainAccessToken } from '@/lib/sessionRefresh';
import {
    AuthSessionStaleError,
    bumpAuthSessionGeneration,
    getAuthSessionGeneration,
    isAuthSessionGenerationCurrent,
    registerTabSession,
} from '@/shared/session/authSessionGeneration';
import { planSyncAuthTokenFromStorage } from '@/shared/session/authStorageSyncPlan';
import { resetAllSync } from '@/shared/session/userScopedStoreRegistry';
import {
    signUp,
    signIn,
    signOut as apiSignOut,
    startAuthSession,
    getMe,
    verifyEmail,
    type SignUpPayload,
    type SignInPayload,
    type AuthResponse,
} from '@/shared/modules/auth/api';

export type AuthUserType = 'STUDENT' | 'EMPLOYEE' | 'SUPER_ADMIN' | 'TRANSPORT_ADMIN' | 'FINANCE_ADMIN';

export type AuthUser = {
    id: string;
    name: string;
    email: string;
    phone_number?: string | null;
    user_type: AuthUserType;
    created_at?: string;
    updated_at?: string;
};

type AuthState = {
    token: string | null;
    user: AuthUser | null;
    isLoading: boolean;
    initialized: boolean;
    error: string | null;
    authSessionGeneration: string;
    tokenAdoptedBeforeGenerationSync: boolean;

    signOut: () => void;
    loadMe: () => Promise<void>;
    verifyAndLogin: (token: string) => Promise<void>;
    refreshSession: (staleAccessToken?: string | null) => Promise<string>;
    syncAuthTokenFromStorage: () => void;

    registerUser: (input: SignUpPayload) => Promise<AuthUser>;
    login: (input: SignInPayload) => Promise<void>;
};

function mapAuthResponseToUser(data: AuthResponse): AuthUser {
    return {
        id: data.id,
        name: data.name,
        email: data.email,
        phone_number: data.phone_number ?? null,
        user_type: data.user_type,
    };
}

export const useAuthStore = create<AuthState>()(
    (set, get) => ({
        token: localStorage.getItem('auth_token'),
        user: null,
        isLoading: false,
        initialized: false,
        error: null,
        authSessionGeneration: getAuthSessionGeneration(),
        tokenAdoptedBeforeGenerationSync: false,

        signOut: () => {
            bumpAuthSessionGeneration();
            resetAllSync();
            localStorage.removeItem('auth_token');
            localStorage.removeItem('refresh_token');
            set({
                token: null,
                user: null,
                error: null,
                isLoading: false,
                initialized: true,
                authSessionGeneration: getAuthSessionGeneration(),
                tokenAdoptedBeforeGenerationSync: false,
            });
            void apiSignOut().catch(() => { });
        },

        syncAuthTokenFromStorage: () => {
            const storedToken = localStorage.getItem('auth_token');
            const remoteGeneration = getAuthSessionGeneration();
            const {
                token,
                user,
                initialized,
                authSessionGeneration: localGeneration,
                tokenAdoptedBeforeGenerationSync,
            } = get();

            const plan = planSyncAuthTokenFromStorage({
                storedToken,
                remoteGeneration,
                localGeneration,
                token,
                hasUser: user != null,
                initialized,
                tokenAdoptedBeforeGenerationSync,
            });

            if (!plan) {
                return;
            }

            if (plan.kind === 'cross_tab_sign_out') {
                let nextGeneration = remoteGeneration;
                if (plan.bumpGenerationLocally) {
                    bumpAuthSessionGeneration();
                    nextGeneration = getAuthSessionGeneration();
                }
                resetAllSync();
                set({
                    token: null,
                    user: null,
                    error: null,
                    authSessionGeneration: nextGeneration,
                    initialized: true,
                    tokenAdoptedBeforeGenerationSync: false,
                });
                return;
            }

            if (plan.kind === 'session_generation_advance') {
                resetAllSync();
                const nextToken =
                    plan.adoptToken !== token ? plan.adoptToken : token;
                set({
                    token: nextToken,
                    user: plan.clearUser ? null : user,
                    error: null,
                    authSessionGeneration: remoteGeneration,
                    initialized: plan.initialized,
                    tokenAdoptedBeforeGenerationSync: false,
                });
                if (plan.loadIdentity && storedToken) {
                    void get().loadMe();
                }
                return;
            }

            set({
                token: storedToken,
                error: null,
                tokenAdoptedBeforeGenerationSync: true,
            });
            if (plan.loadIdentity) {
                void get().loadMe();
            }
        },

        loadMe: async () => {
            const authGeneration = getAuthSessionGeneration();
            const capturedToken = localStorage.getItem('auth_token');

            const loadMeContextStillValid = (): boolean =>
                isAuthSessionGenerationCurrent(authGeneration);

            try {
                if (!capturedToken) {
                    if (!loadMeContextStillValid()) {
                        return;
                    }
                    localStorage.removeItem('refresh_token');
                    set({ token: null, user: null, initialized: true });
                    return;
                }
                const data = await getMe();
                if (!loadMeContextStillValid()) {
                    return;
                }
                const requestToken = data.requestToken ?? capturedToken;
                if (localStorage.getItem('auth_token') !== requestToken) {
                    // The user signed out or the account changed while this was loading, so this
                    // profile is out of date. Load the one for the current token, if there is one.
                    await get().loadMe();
                    return;
                }
                set({
                    token: requestToken,
                    user: mapAuthResponseToUser(data),
                    initialized: true,
                    authSessionGeneration: getAuthSessionGeneration(),
                    tokenAdoptedBeforeGenerationSync: false,
                });
            } catch (e) {
                // If this tab was out of date, catching up has already started another loadMe().
                if (!loadMeContextStillValid() || e instanceof AuthSessionStaleError) {
                    return;
                }
                // If loadMe fails (token expired), we leave it to the axios interceptor
                // to attempt a refresh. We don't clear localStorage here to avoid
                // killing a session that could be refreshed.
                set({ initialized: true });
            }
        },

        verifyAndLogin: async (token: string) => {
            set({ isLoading: true, error: null });
            try {
                await startAuthSession(async () => {
                    const data = await verifyEmail(token);
                    const accessToken = data.auth?.access_token;

                    if (!accessToken) throw new Error('Access token not received');

                    const newUser = mapAuthResponseToUser(data);
                    // The previous user may be unknown, so always clear their data.
                    resetAllSync();

                    bumpAuthSessionGeneration();
                    localStorage.setItem('auth_token', accessToken);
                    localStorage.removeItem('refresh_token');

                    set({
                        token: accessToken,
                        user: newUser,
                        isLoading: false,
                        error: null,
                        initialized: true,
                        authSessionGeneration: getAuthSessionGeneration(),
                        tokenAdoptedBeforeGenerationSync: false,
                    });
                });
            } catch (e) {
                const message = getErrorMessage(e);
                set({ error: message, isLoading: false });
                throw new Error(message);
            }
        },

        refreshSession: async (staleAccessToken?: string | null) => {
            // The session on screen, not the one in storage, which another tab may have replaced.
            const authGeneration = get().authSessionGeneration;
            try {
                const outcome = await obtainAccessToken(staleAccessToken ?? null, authGeneration);

                if (!isAuthSessionGenerationCurrent(authGeneration)) {
                    throw new AuthSessionStaleError();
                }

                // Only the token changes. During startup, loadMe() still has to load the profile
                // before the app is marked as initialized.
                set({
                    token: outcome.accessToken,
                    error: null,
                    authSessionGeneration: getAuthSessionGeneration(),
                    tokenAdoptedBeforeGenerationSync: false,
                });

                return outcome.accessToken;
            } catch (e) {
                console.error('Session refresh failed:', e);
                if (!isAuthSessionGenerationCurrent(authGeneration)) {
                    throw new AuthSessionStaleError();
                }
                if (isRefreshUnauthorized(e)) {
                    get().signOut();
                } else {
                    set({ error: normalizeRefreshFailure(e).getUserMessage() });
                }
                throw e;
            }
        },

        registerUser: async (input) => {
            set({ isLoading: true, error: null });
            try {
                const data = await signUp(input);
                const user = mapAuthResponseToUser(data);
                // Register does not sign in (students must verify; employees may need approval).
                set({ isLoading: false, error: null });
                return user;
            } catch (e) {
                const message = getErrorMessage(e);
                set({ error: message, isLoading: false });
                throw new Error(message);
            }
        },

        login: async (input) => {
            set({ isLoading: true, error: null });
            try {
                await startAuthSession(async () => {
                    const data = await signIn(input);
                    const accessToken = data.auth?.access_token;

                    if (!accessToken) throw new Error('Access token not received');

                    const newUser = mapAuthResponseToUser(data);
                    // The previous user may be unknown, so always clear their data.
                    resetAllSync();

                    bumpAuthSessionGeneration();
                    localStorage.setItem('auth_token', accessToken);
                    localStorage.removeItem('refresh_token');

                    set({
                        token: accessToken,
                        user: newUser,
                        isLoading: false,
                        error: null,
                        initialized: true,
                        authSessionGeneration: getAuthSessionGeneration(),
                        tokenAdoptedBeforeGenerationSync: false,
                    });
                });
            } catch (e) {
                const message = getErrorMessage(e);
                set({ error: message, isLoading: false });
                throw new Error(message);
            }
        },
    })
);

registerTabSession({
    getGeneration: () => useAuthStore.getState().authSessionGeneration,
    resync: () => useAuthStore.getState().syncAuthTokenFromStorage(),
});
