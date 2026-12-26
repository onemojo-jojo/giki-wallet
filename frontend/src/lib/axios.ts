// Axios instance with security configurations
import axios, { type AxiosResponse, type InternalAxiosRequestConfig } from 'axios';
import { AppError, extractAPIError, isRefreshUnauthorized, logError, normalizeRefreshFailure, type APIResponse } from './errors';
import {
    AuthSessionStaleError,
    getAuthSessionGeneration,
    isAuthSessionGenerationCurrent,
    requireCurrentTabSession,
} from '@/shared/session/authSessionGeneration';

// Get API URL from environment variable
const API_URL = import.meta.env.VITE_API_URL || 'http://localhost:8080/';

declare module 'axios' {
    export interface InternalAxiosRequestConfig {
        _authRefreshAttempted?: boolean;
        /** Session that first sent this request; kept when the request is retried. */
        _authSession?: string;
    }
}

// Create axios instance with default config
export const apiClient = axios.create({
    baseURL: API_URL,
    timeout: 60000, // 60 seconds timeout
    headers: {
        'Content-Type': 'application/json',
    },
    withCredentials: true,
});

function isAuthEndpoint(url?: string): boolean {
    if (!url) return false;
    return (
        url.includes('/auth/signin') ||
        url.includes('/auth/refresh') ||
        url.includes('/auth/signout') ||
        url.includes('/auth/verify')
    );
}

function extractBearerToken(config: InternalAxiosRequestConfig): string | null {
    const authHeader = config.headers?.Authorization;
    if (typeof authHeader === 'string') {
        const match = authHeader.match(/^Bearer\s+(.+)$/i);
        if (match?.[1]) {
            return match[1];
        }
    }
    return localStorage.getItem('auth_token');
}

// Request interceptor - Add auth token if available
apiClient.interceptors.request.use(
    (config) => {
        if (config._authSession === undefined) {
            // Auth endpoints do not act for the user on screen, and a stale tab must be able to sign in.
            config._authSession = isAuthEndpoint(config.url)
                ? getAuthSessionGeneration()
                : requireCurrentTabSession();
        } else if (!isAuthSessionGenerationCurrent(config._authSession)) {
            // A retry must never pick up the credentials of a newer session.
            throw new AuthSessionStaleError();
        }

        const token = localStorage.getItem('auth_token');

        if (token) {
            config.headers.Authorization = `Bearer ${token}`;
        }

        return config;
    },
    (error) => Promise.reject(error)
);

// Response interceptor - Handle errors globally
// One refresh per session. Every request that needs it awaits the same promise, so all
// of them settle together, and a new session never waits on an old session's refresh.
let activeRefresh: { session: string; promise: Promise<string> } | null = null;

function refreshOnce(session: string, staleAccessToken: string | null): Promise<string> {
    if (activeRefresh?.session === session) {
        return activeRefresh.promise;
    }

    const promise = import('@/shared/stores/authStore').then(({ useAuthStore }) =>
        useAuthStore.getState().refreshSession(staleAccessToken)
    );
    const refresh = { session, promise };
    activeRefresh = refresh;

    const clear = () => {
        if (activeRefresh === refresh) {
            activeRefresh = null;
        }
    };
    promise.then(clear, clear);

    return promise;
}

function isUnexpectedHtmlResponse(response: AxiosResponse): boolean {
    const rawContentType = response.headers?.['content-type'];
    const contentType =
        typeof rawContentType === 'string' ? rawContentType.toLowerCase() : '';
    if (contentType.includes('text/html')) {
        return true;
    }

    const data = response.data;
    if (typeof data === 'string') {
        const trimmed = data.trim().toLowerCase();
        if (trimmed.startsWith('<!doctype html') || trimmed.startsWith('<html')) {
            return true;
        }
    }

    return false;
}

apiClient.interceptors.response.use(
    (response) => {
        if (isUnexpectedHtmlResponse(response)) {
            return Promise.reject(
                new AppError(
                    'UNEXPECTED_HTML_RESPONSE',
                    'The server returned HTML instead of the expected API response.',
                    response.status
                )
            );
        }

        // For successful responses, unwrap the APIResponse structure
        // and return just the data if available
        const data = response.data as APIResponse<unknown>;

        if (data && typeof data === 'object' && 'success' in data) {
            if (data.success && 'data' in data) {
                // Return just the data payload for successful responses
                response.data = data.data;
            }
        }

        return response;
    },
    async (error) => {
        if (error instanceof AuthSessionStaleError) {
            return Promise.reject(error);
        }

        const appError = extractAPIError(error);

        logError(appError, {
            url: error.config?.url,
            method: error.config?.method,
        });

        if (error.response?.status === 401) {
            const requestUrl = error.config?.url;
            const isAuthRequest = isAuthEndpoint(requestUrl);

            if (isAuthRequest) {
                if (requestUrl?.includes('/auth/refresh')) {
                    return Promise.reject(normalizeRefreshFailure(error));
                }
                return Promise.reject(appError);
            }

            const originalRequest = error.config;
            if (!originalRequest) {
                return Promise.reject(appError);
            }

            if (originalRequest._authRefreshAttempted) {
                return Promise.reject(appError);
            }

            const session = originalRequest._authSession ?? '';
            if (!isAuthSessionGenerationCurrent(session)) {
                return Promise.reject(new AuthSessionStaleError());
            }

            try {
                await refreshOnce(session, extractBearerToken(originalRequest));
            } catch (refreshError) {
                return Promise.reject(
                    isAuthSessionGenerationCurrent(session) || isRefreshUnauthorized(refreshError)
                        ? normalizeRefreshFailure(refreshError)
                        : new AuthSessionStaleError()
                );
            }

            // The request interceptor re-checks the session and attaches the new token.
            originalRequest._authRefreshAttempted = true;
            return apiClient(originalRequest);
        }

        if (error.response?.status === 403) {
            console.error('Access forbidden:', appError.message);
        }

        if (error.code === 'ECONNABORTED') {
            console.warn('Request timed out. The server might be busy or restarting.');
        } else if (error.response?.status >= 500) {
            const data = error.response.data;
            if (typeof data === 'string' && data.includes('<html')) {
                console.warn(`Server error (${error.response.status}): Service is currently unavailable (Proxy/Edge error).`);
            }
        }

        return Promise.reject(appError);
    }
);

export default apiClient;