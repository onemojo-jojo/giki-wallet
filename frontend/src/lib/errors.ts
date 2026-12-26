export interface APIResponse<T = unknown> {
    success: boolean;
    data?: T;
    error?: APIError;
    meta: ResponseMeta;
}

export interface APIError {
    code: string;
    message: string;
    details?: Record<string, unknown>;
}

export interface ResponseMeta {
    request_id: string;
}

export enum CommonErrorCode {
    INVALID_INPUT = 'INVALID_INPUT',
    MISSING_FIELD = 'MISSING_FIELD',

    UNAUTHORIZED = 'UNAUTHORIZED',
    INVALID_TOKEN = 'INVALID_TOKEN',
    FORBIDDEN = 'FORBIDDEN',

    NOT_FOUND = 'NOT_FOUND',
    CONFLICT = 'CONFLICT',

    RATE_LIMIT_EXCEEDED = 'RATE_LIMIT_EXCEEDED',
}

export enum AuthErrorCode {
    INVALID_CREDENTIALS = 'INVALID_CREDENTIALS',

    USER_NOT_FOUND = 'USER_NOT_FOUND',
    USER_INACTIVE = 'USER_INACTIVE',
    USER_NOT_VERIFIED = 'USER_NOT_VERIFIED',
    USER_PENDING_APPROVAL = 'USER_PENDING_APPROVAL',

    INVALID_PASSWORD = 'INVALID_PASSWORD',

    INVALID_VERIFICATION_TOKEN = 'INVALID_VERIFICATION_TOKEN',
    VERIFICATION_TOKEN_EXPIRED = 'VERIFICATION_TOKEN_EXPIRED',

    INVALID_REFRESH_TOKEN = 'INVALID_REFRESH_TOKEN',
    REFRESH_TOKEN_EXPIRED = 'REFRESH_TOKEN_EXPIRED',

    CAPTCHA_REQUIRED = 'CAPTCHA_REQUIRED',
    CAPTCHA_FAILED = 'CAPTCHA_FAILED',
    CAPTCHA_INVALID = 'CAPTCHA_INVALID',
}

export enum UserErrorCode {
    EMAIL_RESTRICTED = 'EMAIL_RESTRICTED',
    INVALID_EMAIL = 'INVALID_EMAIL',
    INVALID_USER_TYPE = 'INVALID_USER_TYPE',

    DUPLICATE_EMAIL = 'DUPLICATE_EMAIL',
    DUPLICATE_PHONE = 'DUPLICATE_PHONE',
    DUPLICATE_REG_ID = 'DUPLICATE_REG_ID',

    MISSING_REG_ID = 'MISSING_REG_ID',
    INVALID_REG_ID = 'INVALID_REG_ID',

    EMAIL_TAKEN = 'EMAIL_TAKEN',
    STUDENT_EMAIL_AS_EMPLOYEE = 'STUDENT_EMAIL_AS_EMPLOYEE',
    NOT_AN_EMPLOYEE = 'NOT_AN_EMPLOYEE',
    ALREADY_VERIFIED = 'ALREADY_VERIFIED',
    USER_HAS_DATA = 'USER_HAS_DATA',
    USER_HAS_RECORDS = 'USER_HAS_RECORDS',
    ALREADY_APPROVED = 'ALREADY_APPROVED',
}

export enum PaymentErrorCode {
    INVALID_PAYMENT_METHOD = 'INVALID_PAYMENT_METHOD',
    INVALID_PHONE = 'INVALID_PHONE',
    INVALID_CNIC = 'INVALID_CNIC',

    TRANSACTION_NOT_FOUND = 'TRANSACTION_NOT_FOUND',
    DUPLICATE_IDEMPOTENCY = 'DUPLICATE_IDEMPOTENCY',
    DUPLICATE_IDEMPOTENCY_KEY = 'DUPLICATE_IDEMPOTENCY_KEY',

    GATEWAY_UNAVAILABLE = 'GATEWAY_UNAVAILABLE',
    TOPUPS_UNAVAILABLE = 'TOPUPS_UNAVAILABLE',
}

export enum WalletErrorCode {
    WALLET_NOT_FOUND = 'WALLET_NOT_FOUND',
    WALLET_INACTIVE = 'WALLET_INACTIVE',
    INSUFFICIENT_BALANCE = 'INSUFFICIENT_BALANCE',
    INSUFFICIENT_FUNDS = 'INSUFFICIENT_FUNDS',
}

export enum TransportErrorCode {
    ROUTE_NOT_FOUND = 'ROUTE_NOT_FOUND',
    INVALID_ROUTE_ID = 'INVALID_ROUTE_ID',
    TRIP_NOT_FOUND = 'TRIP_NOT_FOUND',
    NO_SEATS_AVAILABLE = 'NO_SEATS_AVAILABLE',
    TRIP_FULL = 'TRIP_FULL',
    HOLD_EXPIRED = 'HOLD_EXPIRED',
    TICKET_NOT_FOUND = 'TICKET_NOT_FOUND',
    REFUND_FAILED = 'REFUND_FAILED',
    NO_WEEK_TRIPS_AVAILABLE = 'NO_WEEK_TRIPS_AVAILABLE',

    QUOTA_EXCEEDED = 'QUOTA_EXCEEDED',
    NO_QUOTA_POLICY = 'NO_QUOTA_POLICY',

    INVALID_PASSENGER_NAME = 'INVALID_PASSENGER_NAME',
    CANCELLATION_CLOSED = 'CANCELLATION_CLOSED',

    TRIP_NOT_OPEN = 'TRIP_NOT_OPEN',
    BUS_TYPE_MISMATCH = 'BUS_TYPE_MISMATCH',
    TRIP_HAS_BOOKINGS = 'TRIP_HAS_BOOKINGS',
    MISSING_TRIP_IDS = 'MISSING_TRIP_IDS',
}

// Union type of all error code enums
export type AppErrorCode =
    | CommonErrorCode
    | AuthErrorCode
    | UserErrorCode
    | PaymentErrorCode
    | WalletErrorCode
    | TransportErrorCode
    | string;

export class AppError extends Error {
    public readonly code: string;
    public readonly statusCode: number;
    public readonly details?: Record<string, unknown>;
    public readonly requestId?: string;

    constructor(
        code: string,
        message: string,
        statusCode: number = 500,
        details?: Record<string, unknown>,
        requestId?: string
    ) {
        super(message);
        this.name = 'AppError';
        this.code = code;
        this.statusCode = statusCode;
        this.details = details;
        this.requestId = requestId;

        // Maintains proper stack trace for where our error was thrown
        if (Error.captureStackTrace) {
            Error.captureStackTrace(this, AppError);
        }
    }

    getUserMessage(): string {
        return selectUserFacingMessage(this.code, this.message, this.statusCode);
    }
}

export const ERROR_MESSAGES: Record<string, string> = {
    // --- Common Errors ---
    [CommonErrorCode.INVALID_INPUT]: 'Please check your input and try again',
    [CommonErrorCode.MISSING_FIELD]: 'A required field is missing',

    [CommonErrorCode.UNAUTHORIZED]: 'Please log in to continue',
    [CommonErrorCode.INVALID_TOKEN]: 'Your session has expired. Please log in again',
    [CommonErrorCode.FORBIDDEN]: 'You do not have permission to perform this action',

    [CommonErrorCode.NOT_FOUND]: 'The requested resource could not be found',
    [CommonErrorCode.CONFLICT]: 'The request could not be completed at this time',

    [CommonErrorCode.RATE_LIMIT_EXCEEDED]: 'You are doing that too often. Please try again in a moment',

    // --- Auth Errors ---
    [AuthErrorCode.INVALID_CREDENTIALS]: 'Invalid email or password',

    [AuthErrorCode.USER_NOT_FOUND]: 'Account not found',
    [AuthErrorCode.USER_INACTIVE]: 'Account is inactive. Please contact support',
    [AuthErrorCode.USER_NOT_VERIFIED]: 'Please verify your email address to continue',
    [AuthErrorCode.USER_PENDING_APPROVAL]: 'Your account is pending approval',

    [AuthErrorCode.INVALID_PASSWORD]: 'The password you entered is incorrect',

    [AuthErrorCode.INVALID_VERIFICATION_TOKEN]: 'The verification link is invalid',
    [AuthErrorCode.VERIFICATION_TOKEN_EXPIRED]: 'The verification link has expired',

    [AuthErrorCode.INVALID_REFRESH_TOKEN]: 'Your session has expired. Please log in again',
    [AuthErrorCode.REFRESH_TOKEN_EXPIRED]: 'Your session has expired. Please log in again',

    [AuthErrorCode.CAPTCHA_REQUIRED]: 'Security verification is required. Please complete the challenge and try again.',
    [AuthErrorCode.CAPTCHA_FAILED]: 'Security verification failed. Please try again.',
    [AuthErrorCode.CAPTCHA_INVALID]: 'Security verification is invalid or expired. Please try again.',

    // --- User Errors ---
    [UserErrorCode.EMAIL_RESTRICTED]: 'Please use your @giki.edu.pk email address',
    [UserErrorCode.INVALID_EMAIL]: 'Please enter a valid email address',
    [UserErrorCode.INVALID_USER_TYPE]: 'Invalid account type selected',

    [UserErrorCode.DUPLICATE_EMAIL]: 'An account with this email already exists',
    [UserErrorCode.DUPLICATE_PHONE]: 'This phone number is already registered',
    [UserErrorCode.DUPLICATE_REG_ID]: 'This registration ID is already registered',

    [UserErrorCode.MISSING_REG_ID]: 'Registration ID is required',
    [UserErrorCode.INVALID_REG_ID]: 'Please enter a valid Registration ID',

    [UserErrorCode.EMAIL_TAKEN]: 'Email address is already in use',
    [UserErrorCode.STUDENT_EMAIL_AS_EMPLOYEE]: 'Student emails must register as Student, not Employee',
    [UserErrorCode.NOT_AN_EMPLOYEE]: 'User is not an employee',
    [UserErrorCode.ALREADY_VERIFIED]: 'User is already verified',
    [UserErrorCode.USER_HAS_DATA]: 'Cannot delete user: User has associated tickets or transactions.',
    [UserErrorCode.USER_HAS_RECORDS]: 'This account has payments, bookings or other records, so it was not rejected. It needs a separate review.',
    [UserErrorCode.ALREADY_APPROVED]: 'This employee has already been approved. Deactivate the account first if you still want to reject it.',

    // --- Payment Errors ---
    [PaymentErrorCode.INVALID_PAYMENT_METHOD]: 'The selected payment method is not supported',
    [PaymentErrorCode.INVALID_PHONE]: 'Please enter a valid phone number',
    [PaymentErrorCode.INVALID_CNIC]: 'Please enter a valid CNIC',

    [PaymentErrorCode.TRANSACTION_NOT_FOUND]: 'Transaction details not found',
    [PaymentErrorCode.DUPLICATE_IDEMPOTENCY]: 'This transaction is currently being processed',
    [PaymentErrorCode.DUPLICATE_IDEMPOTENCY_KEY]: 'These payment details do not match your earlier request. Please check your balance, then start a new top-up',

    [PaymentErrorCode.GATEWAY_UNAVAILABLE]: 'Payment service is busy. Please try again later',
    [PaymentErrorCode.TOPUPS_UNAVAILABLE]: 'JazzCash is currently down, so top-ups are unavailable. You can still book tickets if you have enough balance in your wallet.',

    // --- Wallet Errors ---
    [WalletErrorCode.WALLET_NOT_FOUND]: 'Wallet not found',
    [WalletErrorCode.WALLET_INACTIVE]: 'To perform this action, your wallet must be active',
    [WalletErrorCode.INSUFFICIENT_BALANCE]: 'Insufficient balance',
    [WalletErrorCode.INSUFFICIENT_FUNDS]: 'Insufficient funds to complete this action',

    // --- Transport Errors ---
    [TransportErrorCode.ROUTE_NOT_FOUND]: 'Route not found',
    [TransportErrorCode.INVALID_ROUTE_ID]: 'Invalid route selection',
    [TransportErrorCode.TRIP_NOT_FOUND]: 'Trip not found or no longer available',
    [TransportErrorCode.NO_SEATS_AVAILABLE]: 'Sorry, there are no seats available',
    [TransportErrorCode.TRIP_FULL]: 'Sorry, this trip is fully booked',
    [TransportErrorCode.HOLD_EXPIRED]: 'Reservation expired. Please try again',
    [TransportErrorCode.TICKET_NOT_FOUND]: 'Ticket not found',
    [TransportErrorCode.REFUND_FAILED]: 'Refund failed. Please contact support',
    [TransportErrorCode.NO_WEEK_TRIPS_AVAILABLE]: 'No trips scheduled for this week',
    [TransportErrorCode.QUOTA_EXCEEDED]: 'Weekly booking limit reached',
    [TransportErrorCode.NO_QUOTA_POLICY]: 'Booking policy error. Please contact support',
    [TransportErrorCode.INVALID_PASSENGER_NAME]: 'Please enter a valid passenger name',
    [TransportErrorCode.CANCELLATION_CLOSED]: 'Cancellation is no longer allowed for this trip',
    [TransportErrorCode.TRIP_NOT_OPEN]: 'Trip is not open for booking',
    [TransportErrorCode.BUS_TYPE_MISMATCH]: 'This trip is not available for your account type',
    [TransportErrorCode.TRIP_HAS_BOOKINGS]: 'Cannot delete trip with active bookings',
    [TransportErrorCode.MISSING_TRIP_IDS]: 'At least one trip ID is required for export',

    // --- Other Errors ---
    INVALID_RATING: 'Rating must be between 1 and 5',
    GITHUB_UNAVAILABLE: 'GitHub contributors are unavailable right now. Please try again later.',
    UNEXPECTED_HTML_RESPONSE: 'The server returned an unexpected response. Please try again.',
    SESSION_REFRESH_FAILED: "We couldn't refresh your session. Please try again.",
};

const GENERIC_ERROR_MESSAGE = 'An unexpected error occurred. Please try again.';
const NETWORK_ERROR_MESSAGE = 'Network Error';
const TIMEOUT_ERROR_MESSAGE = 'The request timed out. Please try again.';
const CANCELED_ERROR_MESSAGE = 'canceled';

// Created in the browser with status 0, so their text never comes from the backend.
const CLIENT_ERROR_CODES = new Set(['NETWORK_ERROR', 'ECONNABORTED', 'ERR_CANCELED', 'CLIENT_ERROR']);

// Backend messages that may be shown as sent, by error code. A pattern must match the whole
// message, so internal details added to an approved message are never displayed.
const PUBLIC_BACKEND_MESSAGES = new Map<string, RegExp[]>([
    [CommonErrorCode.CONFLICT, [
        /^cannot reduce capacity below sold tickets count \(\d+\)$/,
        /^cannot reduce capacity to \d+: \d+ confirmed ticket\(s\) and \d+ outstanding hold\(s\) require at least \d+ seat\(s\)$/,
        /^Cannot delete trip: dependent records exist \(e\.g\. holds\/stops\)\. Please cancel instead\.$/,
    ]],
    [CommonErrorCode.INVALID_INPUT, [
        /^Invalid input data$/,
        /^booking open offset must be greater than close offset$/,
        /^all user_ids must belong to active student accounts$/,
    ]],
]);

function isPublicBackendMessage(code: string, message: unknown): message is string {
    return typeof message === 'string'
        && (PUBLIC_BACKEND_MESSAGES.get(code)?.some((pattern) => pattern.test(message)) ?? false);
}

function isAxiosLikeError(error: object): boolean {
    return 'isAxiosError' in error || 'response' in error || 'config' in error || 'request' in error;
}

function isCanceledRequest(error: { code?: unknown; name?: unknown; message?: unknown }): boolean {
    return error.code === 'ERR_CANCELED' || error.name === 'CanceledError' || error.name === 'AbortError';
}

function isTimeoutRequest(error: { code?: unknown; message?: unknown }): boolean {
    if (error.code === 'ECONNABORTED' || error.code === 'ETIMEDOUT') {
        return true;
    }

    return typeof error.message === 'string' && /timeout/i.test(error.message);
}

function selectUserFacingMessage(code: string, message: string | undefined, statusCode: number): string {
    if (statusCode === 0 && CLIENT_ERROR_CODES.has(code)) {
        return message || GENERIC_ERROR_MESSAGE;
    }

    if (statusCode < 500 && isPublicBackendMessage(code, message)) {
        return message;
    }

    // This code covers two outcomes, so keep the more specific text when it is ours.
    if (code === 'SESSION_REFRESH_FAILED' && message === SESSION_EXPIRED_MESSAGE) {
        return message;
    }

    return ERROR_MESSAGES[code] || GENERIC_ERROR_MESSAGE;
}

export function extractAPIError(error: unknown): AppError {
    const fallbackError = new AppError('UNKNOWN_ERROR', GENERIC_ERROR_MESSAGE, 500);

    if (error instanceof AppError) {
        return error;
    }

    if (typeof error === 'object' && error !== null && isAxiosLikeError(error)) {
        const axiosError = error as {
            response?: {
                data?: APIResponse<unknown>;
                status?: number;
            };
            message?: string;
            code?: string;
            name?: string;
        };

        if (isCanceledRequest(axiosError)) {
            return new AppError('ERR_CANCELED', CANCELED_ERROR_MESSAGE, 0);
        }

        if (!axiosError.response) {
            if (isTimeoutRequest(axiosError)) {
                return new AppError('ECONNABORTED', TIMEOUT_ERROR_MESSAGE, 0);
            }

            return new AppError('NETWORK_ERROR', NETWORK_ERROR_MESSAGE, 0);
        }

        const responseData = axiosError.response.data;
        const statusCode = axiosError.response.status || 500;

        // Ensure responseData is an object before checking for properties with 'in'
        if (responseData && typeof responseData === 'object' && 'error' in responseData && responseData.error) {
            const apiError = responseData.error;
            const code = apiError.code || 'UNKNOWN_ERROR';
            return new AppError(
                code,
                selectUserFacingMessage(code, apiError.message, statusCode),
                statusCode,
                apiError.details,
                responseData.meta?.request_id
            );
        }

        return new AppError('UNKNOWN_ERROR', GENERIC_ERROR_MESSAGE, statusCode);
    }

    if (error instanceof Error) {
        return new AppError('CLIENT_ERROR', error.message, 0);
    }

    return fallbackError;
}

export function getErrorMessage(error: unknown): string {
    const appError = extractAPIError(error);
    return appError.getUserMessage();
}

export function logError(error: AppError, context?: Record<string, unknown>): void {
    console.error('[AppError]', {
        code: error.code,
        message: error.message,
        userMessage: error.getUserMessage(),
        statusCode: error.statusCode,
        requestId: error.requestId,
        details: error.details,
        context,
    });
}

function getAxiosConfigUrl(error: unknown): string | undefined {
    if (typeof error !== 'object' || error === null || !('config' in error)) {
        return undefined;
    }
    const config = (error as { config?: { url?: string } }).config;
    return config?.url;
}

function getAxiosResponseStatus(error: unknown): number | undefined {
    if (typeof error !== 'object' || error === null || !('response' in error)) {
        return undefined;
    }
    return (error as { response?: { status?: number } }).response?.status;
}

/** The only backend codes that mean the refresh token itself was rejected. */
const DEFINITIVE_REFRESH_FAILURE_CODES = ['INVALID_REFRESH_TOKEN', 'REFRESH_TOKEN_EXPIRED'];

const SESSION_EXPIRED_MESSAGE = ERROR_MESSAGES[AuthErrorCode.INVALID_REFRESH_TOKEN];
const SESSION_REFRESH_FAILED_MESSAGE = ERROR_MESSAGES.SESSION_REFRESH_FAILED;

export function isRefreshUnauthorized(error: unknown): boolean {
    if (error instanceof AppError) {
        return error.details?.isAuthFailure === true;
    }

    const url = getAxiosConfigUrl(error) ?? '';
    if (!url.includes('/auth/refresh')) {
        return false;
    }
    // A bare 401 can come from a proxy, so require the backend's own error code.
    return (
        getAxiosResponseStatus(error) === 401 &&
        DEFINITIVE_REFRESH_FAILURE_CODES.includes(extractAPIError(error).code)
    );
}

export function normalizeRefreshFailure(error: unknown): AppError {
    if (error instanceof AppError) {
        if (error.code === 'SESSION_REFRESH_FAILED' && typeof error.details?.isAuthFailure === 'boolean') {
            return error;
        }

        const isAuthFailure = error.details?.isAuthFailure === true;

        return new AppError(
            'SESSION_REFRESH_FAILED',
            isAuthFailure ? SESSION_EXPIRED_MESSAGE : SESSION_REFRESH_FAILED_MESSAGE,
            error.statusCode,
            { ...(error.details ?? {}), isAuthFailure },
            error.requestId
        );
    }

    const extracted = extractAPIError(error);
    const isAuthFailure = isRefreshUnauthorized(error);

    return new AppError(
        'SESSION_REFRESH_FAILED',
        isAuthFailure ? SESSION_EXPIRED_MESSAGE : SESSION_REFRESH_FAILED_MESSAGE,
        extracted.statusCode,
        { ...(extracted.details ?? {}), isAuthFailure },
        extracted.requestId
    );
}
