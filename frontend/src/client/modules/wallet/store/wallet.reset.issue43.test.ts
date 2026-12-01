import { beforeEach, describe, expect, it } from 'vitest';
import { useWalletModuleStore } from './index';

const KEY = 'idem-store-reset-43';

beforeEach(() => {
    useWalletModuleStore.setState({
        status: 'idle',
        txnRefNo: null,
        paymentUncertainReason: null,
        formData: {
            idempotency_key: KEY,
            amount: '100',
            method: 'MWALLET',
            mobile_number: '03001234567',
            cnic_last_six: '123456',
        },
    });
});

describe('wallet store reset guard (issue #43 audit)', () => {
    it('leaves idle-state reset behavior unchanged', () => {
        useWalletModuleStore.getState().resetPaymentState();
        expect(useWalletModuleStore.getState().status).toBe('idle');
    });

    it('blocks resetPaymentState while processing', () => {
        useWalletModuleStore.setState({
            status: 'processing',
            txnRefNo: 'REF-1',
            paymentUncertainReason: 'initiation_timeout',
        });

        useWalletModuleStore.getState().resetPaymentState();

        expect(useWalletModuleStore.getState().status).toBe('processing');
        expect(useWalletModuleStore.getState().txnRefNo).toBe('REF-1');
        expect(useWalletModuleStore.getState().paymentUncertainReason).toBe('initiation_timeout');
    });
});