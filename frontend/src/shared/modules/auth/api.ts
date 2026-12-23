import { apiClient } from '@/lib/axios';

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
    await apiClient.post('/auth/signout');
}

export async function refreshToken(): Promise<RefreshTokenResponse> {
    const res = await apiClient.post<RefreshTokenResponse>('/auth/refresh');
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
