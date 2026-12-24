export const AUTH_SESSION_GENERATION_STORAGE_KEY = 'auth_session_generation';
const AUTH_SESSION_GEN_KEY = AUTH_SESSION_GENERATION_STORAGE_KEY;
const LEGACY_AUTH_SESSION_EPOCH_KEY = 'auth_session_epoch';

/** Opaque session generation id (shared across tabs via localStorage). */
export type AuthSessionGeneration = string;

function generateSessionGenerationId(): string {
    if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
        return crypto.randomUUID();
    }
    return `sess_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 14)}`;
}

function readSessionGenerationId(): string {
    return localStorage.getItem(AUTH_SESSION_GEN_KEY) ?? '';
}

function clearLegacyEpochKey(): void {
    localStorage.removeItem(LEGACY_AUTH_SESSION_EPOCH_KEY);
}

export function getAuthSessionGeneration(): AuthSessionGeneration {
    return readSessionGenerationId();
}

export function bumpAuthSessionGeneration(): void {
    clearLegacyEpochKey();
    localStorage.setItem(AUTH_SESSION_GEN_KEY, generateSessionGenerationId());
}

export function isAuthSessionGenerationCurrent(generation: AuthSessionGeneration): boolean {
    if (!generation) {
        return readSessionGenerationId() === '';
    }
    return generation === readSessionGenerationId();
}

export class AuthSessionStaleError extends Error {
    constructor() {
        super('Your session has changed. Please try again.');
        this.name = 'AuthSessionStaleError';
    }
}

type TabSession = {
    /** Session whose user this tab is showing. */
    getGeneration: () => AuthSessionGeneration;
    /** Makes this tab show the session in shared storage. */
    resync: () => void;
};

let tabSession: TabSession | null = null;

/** Called by the auth store, which this module and Axios cannot import without a cycle. */
export function registerTabSession(session: TabSession): void {
    tabSession = session;
}

/**
 * Returns the session this tab is showing. Another tab may already have switched accounts in
 * shared storage before this tab handles the `storage` event. An action started here was then
 * meant for the previous user, so this makes the tab catch up and throws.
 */
export function requireCurrentTabSession(): AuthSessionGeneration {
    if (tabSession && !isAuthSessionGenerationCurrent(tabSession.getGeneration())) {
        tabSession.resync();
        throw new AuthSessionStaleError();
    }
    return getAuthSessionGeneration();
}

/**
 * Persist access token only if authGeneration still matches. Pre- and post-check
 * the shared generation id (not atomic across tabs alone); if another tab bumps
 * the generation between check and write, the post-check rolls back only our token write.
 */
export function persistAccessTokenForSession(
    accessToken: string,
    authGeneration: AuthSessionGeneration
): void {
    if (!isAuthSessionGenerationCurrent(authGeneration)) {
        throw new AuthSessionStaleError();
    }

    localStorage.setItem('auth_token', accessToken);
    localStorage.removeItem('refresh_token');

    if (!isAuthSessionGenerationCurrent(authGeneration)) {
        const stored = localStorage.getItem('auth_token');
        if (stored === accessToken) {
            localStorage.removeItem('auth_token');
        }
        throw new AuthSessionStaleError();
    }
}