import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { getBalance, getTransactionStatus, topUp } from '../api';
import { useWalletModuleStore } from '../store';
import { JAZZCASH_PAYMENT_TIMEOUT_SECONDS, useJazzCashPayment } from './useJazzCashPayment';

const topUpMock = vi.mocked(topUp);
const getTransactionStatusMock = vi.mocked(getTransactionStatus);

vi.mock('../api', () => ({
    topUp: vi.fn(),
    getTransactionStatus: vi.fn(),
    getBalance: vi.fn(),
    getHistory: vi.fn(),
}));

const ORIGINAL_IDEMPOTENCY_KEY = 'idem-reset-guard-43';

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

describe('useJazzCashPayment reset guard (issue #43 audit)', () => {
    beforeEach(() => {
        vi.useFakeTimers();
        seedWalletForm();
        topUpMock.mockReset();
        getTransactionStatusMock.mockReset();
        vi.mocked(getBalance).mockResolvedValue({ balance: 100, currency: 'PKR' });
    });

    afterEach(() => {
        vi.clearAllTimers();
        vi.useRealTimers();
        vi.clearAllMocks();
    });

    it('ignores reset during initiation-timeout uncertainty', async () => {
        topUpMock.mockRejectedValueOnce(new Error('timeout of 95000ms exceeded'));

        const { result } = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        await act(async () => {
            await result.current.initiatePayment();
        });

        act(() => {
            result.current.reset();
        });

        expect(useWalletModuleStore.getState().status).toBe('processing');
        expect(useWalletModuleStore.getState().paymentUncertainReason).toBe('initiation_timeout');
        expect(result.current.paymentOutcomeUncertain).toBe(true);
    });

    it('ignores reset after MPIN countdown expiry uncertainty', async () => {
        topUpMock.mockResolvedValueOnce({
            id: 'gw-1',
            txn_ref_no: 'REF-RESET-43',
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

        act(() => {
            result.current.reset();
        });

        expect(useWalletModuleStore.getState().status).toBe('processing');
        expect(useWalletModuleStore.getState().txnRefNo).toBe('REF-RESET-43');
        expect(useWalletModuleStore.getState().paymentUncertainReason).toBe('mpin_window_expired');
    });

    it('preserves uncertain payment across hook unmount and remount', async () => {
        topUpMock.mockRejectedValueOnce(new Error('timeout of 95000ms exceeded'));

        const first = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        await act(async () => {
            await first.result.current.initiatePayment();
        });

        first.unmount();

        const second = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        expect(second.result.current.status).toBe('processing');
        expect(second.result.current.paymentOutcomeUncertain).toBe(true);
        expect(useWalletModuleStore.getState().formData.idempotency_key).toBe(ORIGINAL_IDEMPOTENCY_KEY);

        await act(async () => {
            await second.result.current.initiatePayment();
        });

        expect(topUpMock).toHaveBeenCalledTimes(1);
    });

    it('allows reset after definitive FAILED', async () => {
        topUpMock.mockResolvedValueOnce({
            id: 'gw-1',
            txn_ref_no: 'REF-FAIL-RESET',
            status: 'FAILED',
            message: 'Declined',
            paymentMethod: 'MWALLET',
        });

        const { result } = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        await act(async () => {
            await result.current.initiatePayment();
        });

        act(() => {
            result.current.reset();
        });

        expect(useWalletModuleStore.getState().status).toBe('idle');
        expect(useWalletModuleStore.getState().paymentUncertainReason).toBeNull();
    });

    it('allows reset after authoritative SUCCESS once flow is terminal', async () => {
        topUpMock.mockResolvedValueOnce({
            id: 'gw-1',
            txn_ref_no: 'REF-OK-RESET',
            status: 'SUCCESS',
            paymentMethod: 'MWALLET',
        });

        const { result } = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        await act(async () => {
            await result.current.initiatePayment();
        });

        act(() => {
            result.current.reset();
        });

        expect(useWalletModuleStore.getState().status).toBe('idle');
    });

    it('does not rotate idempotency key when form setters run during processing', async () => {
        useWalletModuleStore.setState({
            status: 'processing',
            paymentUncertainReason: 'initiation_timeout',
        });

        useWalletModuleStore.getState().setAmount('900');
        useWalletModuleStore.getState().setMobileNumber('03009999999');
        useWalletModuleStore.getState().resetFormData();

        expect(useWalletModuleStore.getState().formData.idempotency_key).toBe(ORIGINAL_IDEMPOTENCY_KEY);
    });
});