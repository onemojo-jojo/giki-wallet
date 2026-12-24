import { apiClient } from '@/lib/axios';

/** Bounds how long a hung sign-out can delay the next sign-in. */
const SIGN_OUT_TIMEOUT_MS = 10_000;

// Sign-in, email verification, sign-out and refresh responses all write the same HttpOnly
// refresh cookie, and the browser applies whichever arrives last. Sign-ins and sign-outs
// therefore run one at a time, and each cancels a refresh left over from before it. That only
// covers this tab, so all four also hold AUTH_COOKIE_LOCK, which every tab shares.
const AUTH_COOKIE_LOCK = 'giki-wallet:refresh-access-token';

let refreshController: AbortController | null = null;
let authTransition: Promise<unknown> = Promise.resolve();

export function hasAuthCookieLock(): boolean {
    return typeof navigator !== 'undefined' && typeof navigator.locks?.request === 'function';
}

/**
 * Runs `run` while no other tab can write the refresh cookie. It must cover both the request and
 * storing its result. Not reentrant: `run` must never call this again or wait for something that
 * does. Without Web Locks tabs can overwrite each other's cookie, so refreshing is disabled there.
 */
export async function withAuthCookieLock<T>(run: () => Promise<T>): Promise<T> {
    if (hasAuthCookieLock()) {
        return navigator.locks.request(AUTH_COOKIE_LOCK, run);
    }
    return run();
}

function runAuthTransition<T>(run: () => Promise<T>): Promise<T> {
    refreshController?.abort();
    refreshController = null;

    const result = authTransition.then(() => withAuthCookieLock(run));
    authTransition = result.catch(() => { });
    return result;
}

/**
 * Runs a sign-in after any pending sign-out has settled. `start` must also store the new
 * session, so that a refresh waiting on this transition sees the new session.
 */
export function startAuthSession<T>(start: () => Promise<T>): Promise<T> {
    return runAuthTransition(start);
}

export async function waitForAuthTransition(): Promise<void> {
    let settled: Promise<unknown>;
    do {
        settled = authTransition;
        await settled;
    } while (settled !== authTransition);
}

export type SignUpPayload = {
    name: string;
    email: string;
    phone_number: string;
    password: string;
    user_type: 'STUDENT' | 'EMPLOYEE';
    reg_id: string;
    turnstile_token: string;
};

export type SignInPayload = {
    email: string;
    password: string;
    turnstile_token: string;
};

export type AuthTokensPayload = {
    access_token: string;
    expires_at: number;
};

export type AuthResponse = {
    id: string;
    name: string;
    email: string;
    phone_number?: string;
    user_type: 'STUDENT' | 'EMPLOYEE' | 'SUPER_ADMIN' | 'TRANSPORT_ADMIN' | 'FINANCE_ADMIN';
    auth?: AuthTokensPayload;
};

/** `/auth/refresh` only renews the tokens. The user's profile comes from `/auth/me`. */
export type RefreshTokenResponse = {
    auth: AuthTokensPayload;
};

export async function signUp(payload: SignUpPayload) {
    const res = await apiClient.post<AuthResponse>('/auth/register', payload);
    return res.data;
}


export async function signIn(payload: SignInPayload) {
    const res = await apiClient.post<AuthResponse>('/auth/signin', payload);
    return res.data;
}


export type ProfileResponse = AuthResponse & {
    /** Access token that this response was authenticated with. */
    requestToken?: string;
};

export async function getMe(): Promise<ProfileResponse> {
    const res = await apiClient.get<AuthResponse>('/auth/me');
    // Axios returns the config of the request that succeeded, including a retry's new token.
    const authorization = res.config.headers.Authorization;
    const requestToken =
        typeof authorization === 'string' ? authorization.replace(/^Bearer /, '') : undefined;
    return { ...res.data, requestToken };
}


export async function verifyEmail(token: string) {
    const res = await apiClient.get<AuthResponse>('/auth/verify', { params: { token } });
    return res.data;
}


export async function signOut() {
    await runAuthTransition(async () => {
        // The caller already removed its token. If there is one now, someone signed in while this
        // waited, and the cookie to be cleared would be theirs.
        if (localStorage.getItem('auth_token')) return;
        await apiClient.post('/auth/signout', undefined, { timeout: SIGN_OUT_TIMEOUT_MS });
    });
}

export async function refreshToken(): Promise<RefreshTokenResponse> {
    const controller = new AbortController();
    refreshController = controller;
    const res = await apiClient.post<RefreshTokenResponse>('/auth/refresh', undefined, {
        signal: controller.signal,
    });
    return { auth: res.data.auth };
}

export async function requestPasswordReset(email: string, turnstileToken: string) {
    const res = await apiClient.post<{ message: string }>('/auth/forgot-password', {
        email,
        turnstile_token: turnstileToken,
    });
    return res.data;
}

export async function resetPassword(payload: { token: string; password: string; turnstile_token: string }) {
    const res = await apiClient.post<{ message: string }>('/auth/reset-password', payload);
    return res.data;
}
