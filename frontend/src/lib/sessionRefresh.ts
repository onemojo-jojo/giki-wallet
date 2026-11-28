import type { AuthResponse } from '@/shared/modules/auth/api';
import {
    type AuthSessionGeneration,
    AuthSessionStaleError,
    isAuthSessionGenerationCurrent,
    persistAccessTokenForSession,
} from '@/shared/session/authSessionGeneration';

const REFRESH_LOCK = 'giki-wallet:refresh-access-token';
const AUTH_BROADCAST_CHANNEL = 'giki-wallet-auth';

export type ObtainAccessTokenResult = {
    accessToken: string;
    authResponse?: AuthResponse;
};

function notifyTokenRefreshed(): void {
    if (typeof BroadcastChannel === 'undefined') {
        return;
    }
    try {
        const channel = new BroadcastChannel(AUTH_BROADCAST_CHANNEL);
        channel.postMessage({ type: 'TOKEN_REFRESHED' });
        channel.close();
    } catch {
        // BroadcastChannel is best-effort for cross-tab sync.
    }
}

function assertAuthSessionCurrent(authGeneration: AuthSessionGeneration): void {
    if (!isAuthSessionGenerationCurrent(authGeneration)) {
        throw new AuthSessionStaleError();
    }
}

async function refreshViaHttp(authGeneration: AuthSessionGeneration): Promise<ObtainAccessTokenResult> {
    const { refreshToken } = await import('@/shared/modules/auth/api');
    const data = await refreshToken();
    const accessToken = data.auth?.access_token;

    if (!accessToken) {
        throw new Error('Failed to refresh access token');
    }

    persistAccessTokenForSession(accessToken, authGeneration);
    notifyTokenRefreshed();

    return {
        accessToken,
        authResponse: data,
    };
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
 * Web Locks serializes refresh when available. Without Web Locks, token comparison
 * and browser events reduce duplicate refreshes but cannot guarantee serialization
 * when multiple tabs attempt refresh at the same time.
 */
export async function obtainAccessToken(
    staleAccessToken: string | null,
    authGeneration: AuthSessionGeneration
): Promise<ObtainAccessTokenResult> {
    const run = () => executeWithTokenCompare(staleAccessToken, authGeneration);

    if (typeof navigator !== 'undefined' && navigator.locks?.request) {
        return navigator.locks.request(REFRESH_LOCK, run);
    }

    return run();
}