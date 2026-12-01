import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { getBalance, getTransactionStatus, topUp } from '../api';
import { useWalletModuleStore } from '../store';
import { JAZZCASH_PAYMENT_TIMEOUT_SECONDS, useJazzCashPayment } from './useJazzCashPayment';
import { MPIN_WINDOW_EXPIRED_UNCERTAIN_MESSAGE } from './jazzCashInitiation';

const topUpMock = vi.mocked(topUp);
const getTransactionStatusMock = vi.mocked(getTransactionStatus);
const getBalanceMock = vi.mocked(getBalance);

vi.mock('../api', () => ({
    topUp: vi.fn(),
    getTransactionStatus: vi.fn(),
    getBalance: vi.fn(),
    getHistory: vi.fn(),
}));

const ORIGINAL_IDEMPOTENCY_KEY = 'idem-countdown-audit-43';

function seedWalletForm() {
    useWalletModuleStore.setState({
        formData: {
            idempotency_key: ORIGINAL_IDEMPOTENCY_KEY,
            amount: '500',
            method: 'MWALLET',
            mobile_number: '03001234567',
            cnic_last_six: '123456',
        },
        status: 'idle',
        timeLeft: 120,
        txnRefNo: null,
        errorMessage: null,
        paymentUncertainReason: null,
    });
}

describe('useJazzCashPayment hook countdown safety (issue #43 follow-up)', () => {
    beforeEach(() => {
        vi.useFakeTimers();
        seedWalletForm();
        topUpMock.mockReset();
        getTransactionStatusMock.mockReset();
        getBalanceMock.mockResolvedValue({ balance: 100, currency: 'PKR' });
    });

    afterEach(() => {
        vi.clearAllTimers();
        vi.useRealTimers();
        vi.clearAllMocks();
    });

    it('stays processing after initiation timeout and MPIN countdown expiry', async () => {
        topUpMock.mockRejectedValueOnce(new Error('timeout of 95000ms exceeded'));

        const { result } = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        await act(async () => {
            await result.current.initiatePayment();
        });

        await act(async () => {
            vi.advanceTimersByTime(JAZZCASH_PAYMENT_TIMEOUT_SECONDS * 1000);
        });

        expect(useWalletModuleStore.getState().status).toBe('processing');
        expect(useWalletModuleStore.getState().errorMessage).toBeNull();
        expect(result.current.paymentOutcomeUncertain).toBe(true);
        expect(result.current.statusMessage.toLowerCase()).not.toContain('try again');
        expect(useWalletModuleStore.getState().formData.idempotency_key).toBe(ORIGINAL_IDEMPOTENCY_KEY);
        expect(topUpMock).toHaveBeenCalledTimes(1);
    });

    it('keeps polling after countdown expiry when a txn reference exists', async () => {
        topUpMock.mockResolvedValueOnce({
            id: 'gw-1',
            txn_ref_no: 'REF-MPIN-43',
            status: 'PENDING',
            paymentMethod: 'MWALLET',
        });
        getTransactionStatusMock.mockResolvedValue({
            id: 'gw-1',
            txn_ref_no: 'REF-MPIN-43',
            status: 'PENDING',
            paymentMethod: 'MWALLET',
        });

        const { result } = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        await act(async () => {
            await result.current.initiatePayment();
        });

        await act(async () => {
            vi.advanceTimersByTime(JAZZCASH_PAYMENT_TIMEOUT_SECONDS * 1000);
        });

        expect(useWalletModuleStore.getState().status).toBe('processing');
        expect(useWalletModuleStore.getState().txnRefNo).toBe('REF-MPIN-43');
        expect(result.current.statusMessage).toBe(MPIN_WINDOW_EXPIRED_UNCERTAIN_MESSAGE);

        await act(async () => {
            vi.advanceTimersByTime(2000);
        });

        expect(getTransactionStatusMock).toHaveBeenCalled();
        expect(topUpMock).toHaveBeenCalledTimes(1);
    });

    it('transitions to success when polling receives authoritative SUCCESS', async () => {
        topUpMock.mockResolvedValueOnce({
            id: 'gw-1',
            txn_ref_no: 'REF-OK-43',
            status: 'PENDING',
            paymentMethod: 'MWALLET',
        });
        getTransactionStatusMock.mockResolvedValueOnce({
            id: 'gw-1',
            txn_ref_no: 'REF-OK-43',
            status: 'SUCCESS',
            paymentMethod: 'MWALLET',
        });

        const { result } = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        await act(async () => {
            await result.current.initiatePayment();
        });

        await act(async () => {
            await vi.advanceTimersByTimeAsync(2000);
            await Promise.resolve();
        });

        expect(result.current.status).toBe('success');
        expect(getTransactionStatusMock).toHaveBeenCalled();
    });

    it('transitions to failed on definitive FAILED from initiation', async () => {
        topUpMock.mockResolvedValueOnce({
            id: 'gw-1',
            txn_ref_no: 'REF-FAIL-43',
            status: 'FAILED',
            message: 'Insufficient balance',
            paymentMethod: 'MWALLET',
        });

        const { result } = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        await act(async () => {
            await result.current.initiatePayment();
        });

        expect(result.current.status).toBe('failed');
        expect(result.current.errorMessage).toBe('Insufficient balance');
    });

    it('does not start another top-up while processing', async () => {
        topUpMock.mockImplementation(
            () =>
                new Promise(() => {
                    /* keep in-flight */
                })
        );

        const { result } = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        await act(async () => {
            void result.current.initiatePayment();
        });

        await act(async () => {
            await result.current.initiatePayment();
        });

        expect(topUpMock).toHaveBeenCalledTimes(1);
        expect(useWalletModuleStore.getState().formData.idempotency_key).toBe(ORIGINAL_IDEMPOTENCY_KEY);
    });
});