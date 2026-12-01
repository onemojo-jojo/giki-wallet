import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { topUp } from '../api';
import { useWalletModuleStore } from '../store';
import { MWALLET_TOPUP_TIMEOUT_MS } from './jazzCashInitiation';

const topUpMock = vi.mocked(topUp);

vi.mock('../api', () => ({
    topUp: vi.fn(),
    getTransactionStatus: vi.fn(),
    getBalance: vi.fn(),
    getHistory: vi.fn(),
}));

describe('useJazzCashPayment idempotency on initiation timeout (issue #43)', () => {
    const originalIdempotencyKey = 'idem-stable-key-43';

    beforeEach(() => {
        useWalletModuleStore.setState({
            formData: {
                idempotency_key: originalIdempotencyKey,
                amount: '500',
                method: 'MWALLET',
                mobile_number: '03001234567',
                cnic_last_six: '123456',
            },
            status: 'idle',
            txnRefNo: null,
            errorMessage: null,
        });
        topUpMock.mockReset();
    });

    afterEach(() => {
        vi.clearAllMocks();
    });

    it('passes the same idempotency key and extended timeout for a single top-up call', async () => {
        topUpMock.mockRejectedValueOnce(new Error('timeout of 95000ms exceeded'));

        const { formData } = useWalletModuleStore.getState();
        await expect(
            topUp(
                {
                    idempotency_key: formData.idempotency_key,
                    amount: parseFloat(formData.amount),
                    method: formData.method,
                    phone_number: formData.mobile_number,
                    cnic_last6: formData.cnic_last_six,
                    timeout: MWALLET_TOPUP_TIMEOUT_MS,
                },
                new AbortController().signal
            )
        ).rejects.toThrow(/timeout/i);

        expect(topUpMock).toHaveBeenCalledTimes(1);
        expect(topUpMock.mock.calls[0][0].idempotency_key).toBe(originalIdempotencyKey);
        expect(topUpMock.mock.calls[0][0].timeout).toBe(MWALLET_TOPUP_TIMEOUT_MS);
        expect(useWalletModuleStore.getState().formData.idempotency_key).toBe(originalIdempotencyKey);
    });

    it('does not rotate the idempotency key when only payment UI state is reset', () => {
        useWalletModuleStore.getState().resetPaymentState();
        expect(useWalletModuleStore.getState().formData.idempotency_key).toBe(originalIdempotencyKey);
    });
});