import type { TopUpResult } from '../api';
import type { PaymentStatus } from '../types';

/** JazzCash HTTP client timeout (45s) plus a follow-up inquiry on initiation (up to 45s). */
export const MWALLET_TOPUP_TIMEOUT_MS = 95_000;

export const INITIATION_UNCERTAIN_MESSAGE =
    "We're still confirming your payment. Please wait and do not submit another payment.";

export const MPIN_WINDOW_EXPIRED_UNCERTAIN_MESSAGE =
    'The JazzCash approval window has ended, but your payment may still be processing. Please wait and do not submit another payment.';

export type PaymentUncertainReason = 'initiation_timeout' | 'mpin_window_expired';

export function resolveUncertainStatusMessage(reason: PaymentUncertainReason): string {
    return reason === 'mpin_window_expired'
        ? MPIN_WINDOW_EXPIRED_UNCERTAIN_MESSAGE
        : INITIATION_UNCERTAIN_MESSAGE;
}

/** Advances the MPIN approval countdown by one second. */
export function tickMpinCountdown(prev: number): { next: number; expired: boolean } {
    if (prev <= 1) {
        return { next: 0, expired: true };
    }
    return { next: prev - 1, expired: false };
}

export type InitiationAction =
    | { type: 'success' }
    | { type: 'redirect'; url: string }
    | { type: 'continue_polling'; txnRefNo: string }
    | { type: 'failed'; message: string }
    | { type: 'initiation_uncertain' };

export function resolveInitiationAction(result: TopUpResult): InitiationAction {
    if (result.status === 'SUCCESS') {
        return { type: 'success' };
    }

    if (result.redirect) {
        return { type: 'redirect', url: result.redirect };
    }

    if (result.status === 'PENDING' || result.status === 'UNKNOWN') {
        if (!result.txn_ref_no) {
            return { type: 'initiation_uncertain' };
        }
        return { type: 'continue_polling', txnRefNo: result.txn_ref_no };
    }

    if (result.status === 'FAILED') {
        return { type: 'failed', message: result.message || 'Initiation failed' };
    }

    return { type: 'failed', message: result.message || 'Initiation failed' };
}

export function isAwaitingPaymentStatus(status: PaymentStatus): boolean {
    return status === 'PENDING' || status === 'UNKNOWN';
}

export function isTopUpInitiationTimeout(error: unknown): boolean {
    if (typeof error !== 'object' || error === null) {
        return false;
    }

    const message = 'message' in error && typeof (error as Error).message === 'string'
        ? (error as Error).message
        : '';

    return /timeout|ECONNABORTED/i.test(message);
}

export function resolvePollAction(status: PaymentStatus): 'success' | 'failed' | 'continue' {
    if (status === 'SUCCESS') {
        return 'success';
    }
    if (status === 'FAILED') {
        return 'failed';
    }
    return 'continue';
}

export function pollFailureMessage(message?: string): string {
    return message || 'Transaction failed';
}