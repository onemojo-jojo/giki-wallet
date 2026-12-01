import { describe, expect, it } from 'vitest';
import type { TopUpResult } from '../api';
import {
    INITIATION_UNCERTAIN_MESSAGE,
    MWALLET_TOPUP_TIMEOUT_MS,
    isTopUpInitiationTimeout,
    resolveInitiationAction,
    resolvePollAction,
    tickMpinCountdown,
} from './jazzCashInitiation';

const baseResult = (overrides: Partial<TopUpResult>): TopUpResult => ({
    id: 'txn-1',
    txn_ref_no: 'REF-123',
    status: 'PENDING',
    paymentMethod: 'MWALLET',
    ...overrides,
});

describe('JazzCash MWallet initiation (issue #43)', () => {
    it('treats UNKNOWN with a reference as continue polling', () => {
        const action = resolveInitiationAction(
            baseResult({ status: 'UNKNOWN', message: 'Awaiting confirmation' })
        );
        expect(action).toEqual({ type: 'continue_polling', txnRefNo: 'REF-123' });
    });

    it('keeps PENDING behavior unchanged', () => {
        const action = resolveInitiationAction(baseResult({ status: 'PENDING' }));
        expect(action).toEqual({ type: 'continue_polling', txnRefNo: 'REF-123' });
    });

    it('handles SUCCESS', () => {
        expect(resolveInitiationAction(baseResult({ status: 'SUCCESS' }))).toEqual({ type: 'success' });
    });

    it('handles definitive FAILED', () => {
        const action = resolveInitiationAction(
            baseResult({ status: 'FAILED', message: 'Insufficient balance' })
        );
        expect(action).toEqual({ type: 'failed', message: 'Insufficient balance' });
    });

    it('marks initiation uncertain when reference is missing', () => {
        const action = resolveInitiationAction(
            baseResult({ status: 'PENDING', txn_ref_no: '' })
        );
        expect(action).toEqual({ type: 'initiation_uncertain' });
    });

    it('detects axios initiation timeouts without treating them as payment failure', () => {
        expect(isTopUpInitiationTimeout(new Error('timeout of 45000ms exceeded'))).toBe(true);
        expect(isTopUpInitiationTimeout(new Error('ECONNABORTED'))).toBe(true);
        expect(isTopUpInitiationTimeout(new Error('Payment service is busy'))).toBe(false);
    });

    it('keeps polling for PENDING and UNKNOWN status checks', () => {
        expect(resolvePollAction('PENDING')).toBe('continue');
        expect(resolvePollAction('UNKNOWN')).toBe('continue');
        expect(resolvePollAction('SUCCESS')).toBe('success');
        expect(resolvePollAction('FAILED')).toBe('failed');
    });

    it('uses an MWallet timeout longer than the backend worst case', () => {
        expect(MWALLET_TOPUP_TIMEOUT_MS).toBeGreaterThan(90_000);
    });

    it('uses guidance that does not urge an immediate retry', () => {
        expect(INITIATION_UNCERTAIN_MESSAGE.toLowerCase()).not.toContain('try again');
        expect(INITIATION_UNCERTAIN_MESSAGE.toLowerCase()).toContain('do not submit another payment');
    });

    it('marks MPIN countdown expiry without implying payment failure', () => {
        expect(tickMpinCountdown(2)).toEqual({ next: 1, expired: false });
        expect(tickMpinCountdown(1)).toEqual({ next: 0, expired: true });
    });
});