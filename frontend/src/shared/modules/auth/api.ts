import { apiClient } from '@/lib/axios';

/** Bounds how long a hung sign-out can delay the next sign-in. */
const SIGN_OUT_TIMEOUT_MS = 10_000;

// Sign-in, email verification, sign-out and refresh responses all write the same HttpOnly
// refresh cookie, and the browser applies whichever arrives last. Sign-ins and sign-outs
// therefore run one at a time, and each cancels a refresh left over from before it.
let refreshController: AbortController | null = null;
let authTransition: Promise<unknown> = Promise.resolve();

function runAuthTransition<T>(run: () => Promise<T>): Promise<T> {
    refreshController?.abort();
    refreshController = null;

    const result = authTransition.then(run);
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

export type AuthResponse = {
    id: string;
    name: string;
    email: string;
    phone_number?: string;
    user_type: 'STUDENT' | 'EMPLOYEE' | 'SUPER_ADMIN' | 'TRANSPORT_ADMIN' | 'FINANCE_ADMIN';
    auth?: {
        access_token: string;
        expires_at: number;
    };
};

export async function signUp(payload: SignUpPayload) {
    const res = await apiClient.post<AuthResponse>('/auth/register', payload);
    return res.data;
}


export async function signIn(payload: SignInPayload) {
    const res = await apiClient.post<AuthResponse>('/auth/signin', payload);
    return res.data;
}


export async function getMe() {
    const res = await apiClient.get<AuthResponse>('/auth/me');
    return res.data;
}


export async function verifyEmail(token: string) {
    const res = await apiClient.get<AuthResponse>('/auth/verify', { params: { token } });
    return res.data;
}


export async function signOut() {
    await runAuthTransition(() =>
        apiClient.post('/auth/signout', undefined, { timeout: SIGN_OUT_TIMEOUT_MS })
    );
}

export async function refreshToken() {
    const controller = new AbortController();
    refreshController = controller;
    const res = await apiClient.post<AuthResponse>('/auth/refresh', undefined, {
        signal: controller.signal,
    });
    return res.data;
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
