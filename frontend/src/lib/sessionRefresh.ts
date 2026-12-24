import { AppError, AuthErrorCode, normalizeRefreshFailure } from '@/lib/errors';
import {
    type AuthSessionGeneration,
    AuthSessionStaleError,
    isAuthSessionGenerationCurrent,
    persistAccessTokenForSession,
} from '@/shared/session/authSessionGeneration';

export type ObtainAccessTokenResult = {
    accessToken: string;
};

function assertAuthSessionCurrent(authGeneration: AuthSessionGeneration): void {
    if (!isAuthSessionGenerationCurrent(authGeneration)) {
        throw new AuthSessionStaleError();
    }
}

async function refreshViaHttp(authGeneration: AuthSessionGeneration): Promise<ObtainAccessTokenResult> {
    const { refreshToken } = await import('@/shared/modules/auth/api');

    // The session may have ended while waiting for the lock or for a sign-in/sign-out.
    assertAuthSessionCurrent(authGeneration);

    const data = await refreshToken();
    const accessToken = data.auth?.access_token;

    if (!accessToken) {
        throw new Error('Failed to refresh access token');
    }

    persistAccessTokenForSession(accessToken, authGeneration);

    return { accessToken };
}

async function executeWithTokenCompare(
    staleAccessToken: string | null,
    authGeneration: AuthSessionGeneration
): Promise<ObtainAccessTokenResult> {
    const current = localStorage.getItem('auth_token');

    if (current && staleAccessToken && current !== staleAccessToken) {
        assertAuthSessionCurrent(authGeneration);
        return { accessToken: current };
    }

    return refreshViaHttp(authGeneration);
}

/**
 * Cross-tab refresh coordination.
 * Refresh tokens are single-use: if two tabs send the same one, the backend treats the
 * second as reuse and revokes every session. The auth cookie lock serializes the tabs, and the
 * token comparison lets the second tab adopt the token the first one stored. Other tabs learn
 * about the new token from the `storage` event.
 *
 * Without Web Locks the cookie may belong to an account that another tab used, and refreshing
 * could then give this tab that account's token. The session ends instead, as if the refresh
 * token had been rejected, and the user has to sign in again.
 */
export async function obtainAccessToken(
    staleAccessToken: string | null,
    authGeneration: AuthSessionGeneration
): Promise<ObtainAccessTokenResult> {
    const { hasAuthCookieLock, waitForAuthTransition, withAuthCookieLock } = await import('@/shared/modules/auth/api');

    // Wait before taking the lock: a pending sign-in or sign-out needs the lock to finish.
    await waitForAuthTransition();

    if (!hasAuthCookieLock()) {
        assertAuthSessionCurrent(authGeneration);
        throw normalizeRefreshFailure(
            new AppError(AuthErrorCode.INVALID_REFRESH_TOKEN, '', 401, { isAuthFailure: true })
        );
    }

    return withAuthCookieLock(() => executeWithTokenCompare(staleAccessToken, authGeneration));
}