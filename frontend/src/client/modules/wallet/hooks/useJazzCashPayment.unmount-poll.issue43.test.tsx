import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { getBalance, getTransactionStatus, topUp } from '../api';
import { useWalletModuleStore } from '../store';
import { isJazzCashStatusPollingActive } from './jazzCashPolling';
import { useJazzCashPayment } from './useJazzCashPayment';

const topUpMock = vi.mocked(topUp);
const getTransactionStatusMock = vi.mocked(getTransactionStatus);

vi.mock('../api', () => ({
    topUp: vi.fn(),
    getTransactionStatus: vi.fn(),
    getBalance: vi.fn(),
    getHistory: vi.fn(),
}));

describe('useJazzCashPayment async initiation / unmount polling (issue #43)', () => {
    let resolveTopUp!: (value: Awaited<ReturnType<typeof topUp>>) => void;

    beforeEach(() => {
        vi.useFakeTimers();
        topUpMock.mockReset();
        getTransactionStatusMock.mockReset();
        vi.mocked(getBalance).mockResolvedValue({ balance: 100, currency: 'PKR' });

        useWalletModuleStore.setState({
            formData: {
                idempotency_key: 'idem-unmount-poll-43',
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

        topUpMock.mockImplementation(
            () =>
                new Promise((resolve) => {
                    resolveTopUp = resolve;
                })
        );

        getTransactionStatusMock.mockResolvedValue({
            id: 'gw-1',
            txn_ref_no: 'REF-UNMOUNT-43',
            status: 'PENDING',
            paymentMethod: 'MWALLET',
        });
    });

    afterEach(() => {
        vi.clearAllTimers();
        vi.useRealTimers();
        vi.clearAllMocks();
    });

    it('runs a single polling chain when initiation resolves after unmount and remount', async () => {
        const first = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        await act(async () => {
            void first.result.current.initiatePayment();
        });

        first.unmount();

        await act(async () => {
            resolveTopUp({
                id: 'gw-1',
                txn_ref_no: 'REF-UNMOUNT-43',
                status: 'PENDING',
                paymentMethod: 'MWALLET',
            });
        });

        expect(useWalletModuleStore.getState().txnRefNo).toBe('REF-UNMOUNT-43');
        expect(isJazzCashStatusPollingActive()).toBe(false);

        const second = renderHook(() => useJazzCashPayment(500, '03001234567', '123456'));

        expect(second.result.current.status).toBe('processing');
        expect(isJazzCashStatusPollingActive()).toBe(true);

        await act(async () => {
            await vi.advanceTimersByTimeAsync(2500);
        });

        expect(getTransactionStatusMock.mock.calls.length).toBeLessThanOrEqual(3);
        expect(getTransactionStatusMock.mock.calls.length).toBeGreaterThanOrEqual(2);
        expect(topUpMock).toHaveBeenCalledTimes(1);
    });
});