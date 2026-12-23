import { apiClient } from '@/lib/axios';
import { hasAuthUserIdentity } from '@/shared/modules/auth/authUserIdentity';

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

/** Raw `/auth/refresh` payload before client-side identity sanitization. */
export type RefreshTokenWireResponse = {
    auth: AuthTokensPayload;
} & Partial<AuthResponse>;

/** Sanitized `/auth/refresh` result without a client-trusted user profile. */
export type SanitizedRefreshTokenAuthOnly = {
    auth: AuthTokensPayload;
    id?: never;
    name?: never;
    email?: never;
    phone_number?: never;
    user_type?: never;
};

/** Sanitized `/auth/refresh` result with a complete trusted user profile. */
export type SanitizedRefreshTokenWithIdentity = {
    auth: AuthTokensPayload;
    id: string;
    name: string;
    email: string;
    user_type: AuthResponse['user_type'];
    phone_number?: string;
};

export type SanitizedRefreshTokenResponse =
    | SanitizedRefreshTokenAuthOnly
    | SanitizedRefreshTokenWithIdentity;

export function sanitizeRefreshTokenResponse(
    raw: RefreshTokenWireResponse,
): SanitizedRefreshTokenResponse {
    const auth = raw.auth;
    if (!hasAuthUserIdentity(raw)) {
        const tokensOnly: SanitizedRefreshTokenAuthOnly = { auth };
        return tokensOnly;
    }
    const withIdentity: SanitizedRefreshTokenWithIdentity = {
        auth,
        id: raw.id,
        name: raw.name,
        email: raw.email,
        phone_number: raw.phone_number,
        user_type: raw.user_type,
    };
    return withIdentity;
}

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
    await apiClient.post('/auth/signout');
}

export async function refreshToken(): Promise<SanitizedRefreshTokenResponse> {
    const res = await apiClient.post<RefreshTokenWireResponse>('/auth/refresh');
    return sanitizeRefreshTokenResponse(res.data);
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
