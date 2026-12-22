// Axios instance with security configurations
import axios, { type AxiosResponse, type InternalAxiosRequestConfig } from 'axios';
import { AppError, extractAPIError, logError, normalizeRefreshFailure, type APIResponse } from './errors';

// Get API URL from environment variable
const API_URL = import.meta.env.VITE_API_URL || 'http://localhost:8080/';

declare module 'axios' {
    export interface InternalAxiosRequestConfig {
        _authRefreshAttempted?: boolean;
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
        url.includes('/auth/signout')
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
        const token = localStorage.getItem('auth_token');

        if (token) {
            config.headers.Authorization = `Bearer ${token}`;
        }

        return config;
    },
    (error) => Promise.reject(error)
);

// Response interceptor - Handle errors globally
let isRefreshing = false;

type RefreshSubscriber = {
    onSuccess: (token: string) => void;
    onFailure: (error: unknown) => void;
};

let refreshSubscribers: RefreshSubscriber[] = [];

const subscribeTokenRefresh = (onSuccess: (token: string) => void, onFailure: (error: unknown) => void) => {
    refreshSubscribers.push({ onSuccess, onFailure });
};

const onRefreshed = (token: string) => {
    refreshSubscribers.forEach((cb) => cb.onSuccess(token));
    refreshSubscribers = [];
};

const onRefreshFailed = (error: unknown) => {
    refreshSubscribers.forEach((cb) => cb.onFailure(error));
    refreshSubscribers = [];
};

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

            if (!isRefreshing) {
                isRefreshing = true;
                const staleAccessToken = extractBearerToken(originalRequest);

                try {
                    const { useAuthStore } = await import('@/shared/stores/authStore');
                    const newToken = await useAuthStore.getState().refreshSession(staleAccessToken);

                    isRefreshing = false;
                    onRefreshed(newToken);
                    originalRequest._authRefreshAttempted = true;
                    originalRequest.headers.Authorization = `Bearer ${newToken}`;
                    return apiClient(originalRequest);
                } catch (refreshError) {
                    isRefreshing = false;
                    const normalized = normalizeRefreshFailure(refreshError);
                    onRefreshFailed(normalized);
                    return Promise.reject(normalized);
                }
            }

            return new Promise((resolve, reject) => {
                subscribeTokenRefresh(
                    (token) => {
                        originalRequest._authRefreshAttempted = true;
                        originalRequest.headers.Authorization = `Bearer ${token}`;
                        resolve(apiClient(originalRequest));
                    },
                    (refreshError) => reject(refreshError)
                );
            });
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