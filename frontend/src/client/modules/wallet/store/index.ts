import { create } from 'zustand';
import { getBalance, getHistory, topUp, getTransactionStatus, type ApiTransaction } from '../api';
import { type PaymentUncertainReason } from '../types';
import { z } from 'zod';
import { topUpFormSchema } from '../validators';

export type PaymentFlowStatus = 'idle' | 'initiating' | 'processing' | 'success' | 'failed';
export type TopUpFormData = z.infer<typeof topUpFormSchema>;

interface WalletState {
    // Data Slice
    balance: number;
    currency: string;
    transactions: ApiTransaction[];
    isDataLoading: boolean;
    dataError: string | null;

    // Actions
    fetchBalance: () => Promise<void>;
    fetchHistory: () => Promise<void>;
}

interface PaymentState {
    // Payment UI Slice
    status: PaymentFlowStatus;
    timeLeft: number;
    txnRefNo: string | null;
    errorMessage: string | null;
    paymentUncertainReason: PaymentUncertainReason | null;

    // Actions
    setStatus: (status: PaymentFlowStatus) => void;
    setTimeLeft: (time: number | ((prev: number) => number)) => void;
    setTxnRefNo: (ref: string | null) => void;
    setErrorMessage: (msg: string | null) => void;
    setPaymentUncertainReason: (reason: PaymentUncertainReason | null) => void;
    resetPaymentState: () => void;
}

interface TopUpFormState {
    // Form Data Slice
    formData: TopUpFormData;

    // Actions
    setAmount: (amount: string) => void;
    setMobileNumber: (mobile: string) => void;
    setCnicLastSix: (cnic: string) => void;
    setMethod: (method: 'MWALLET' | 'CARD') => void;
    resetFormData: () => void;
}

type WalletModuleStore = WalletState & PaymentState & TopUpFormState;

const generateIdempotencyKey = () => {
    return typeof crypto.randomUUID === 'function'
        ? crypto.randomUUID()
        : Math.random().toString(36).substring(2) + Date.now().toString(36);
};

export const useWalletModuleStore = create<WalletModuleStore>((set, get) => ({
    // Initial Data State
    balance: 0,
    currency: 'PKR',
    transactions: [],
    isDataLoading: false,
    dataError: null,

    // Initial Payment State
    status: 'idle',
    timeLeft: 120,
    txnRefNo: null,
    errorMessage: null,
    paymentUncertainReason: null,

    // Initial Form Data State
    formData: {
        idempotency_key: generateIdempotencyKey(),
        amount: '',
        method: 'MWALLET',
        mobile_number: '',
        cnic_last_six: '',
    },

    // Data Actions
    fetchBalance: async () => {
        set({ isDataLoading: true, dataError: null });
        try {
            const data = await getBalance();
            set({ balance: data.balance, currency: data.currency, isDataLoading: false });
        } catch (error: any) {
            set({ dataError: error.message || 'Failed to fetch balance', isDataLoading: false });
        }
    },

    fetchHistory: async () => {
        set({ isDataLoading: true, dataError: null });
        try {
            const data = await getHistory();
            set({ transactions: data, isDataLoading: false });
        } catch (error: any) {
            set({ dataError: error.message || 'Failed to fetch history', isDataLoading: false });
        }
    },

    // Payment UI Actions
    setStatus: (status) => set({ status }),
    setTimeLeft: (time) => set((state) => ({
        timeLeft: typeof time === 'function' ? time(state.timeLeft) : time
    })),
    setTxnRefNo: (txnRefNo) => set({ txnRefNo }),
    setErrorMessage: (errorMessage) => set({ errorMessage }),
    setPaymentUncertainReason: (paymentUncertainReason) => set({ paymentUncertainReason }),
    resetPaymentState: () => {
        if (get().status === 'processing') {
            return;
        }
        set({
            status: 'idle',
            timeLeft: 120,
            txnRefNo: null,
            errorMessage: null,
            paymentUncertainReason: null,
        });
    },

    // TopUp Form Actions
    setAmount: (amount) => {
        if (get().status === 'processing') {
            return;
        }
        set((state) => ({
            formData: {
                ...state.formData,
                amount,
                idempotency_key: generateIdempotencyKey(),
            }
        }));
    },

    setMobileNumber: (mobile_number) => {
        if (get().status === 'processing') {
            return;
        }
        set((state) => ({
            formData: {
                ...state.formData,
                mobile_number,
                idempotency_key: generateIdempotencyKey(),
            }
        }));
    },

    setCnicLastSix: (cnic_last_six) => {
        if (get().status === 'processing') {
            return;
        }
        set((state) => ({
            formData: {
                ...state.formData,
                cnic_last_six,
                idempotency_key: generateIdempotencyKey(),
            }
        }));
    },

    setMethod: (method) => {
        if (get().status === 'processing') {
            return;
        }
        set((state) => ({
            formData: {
                ...state.formData,
                method,
                idempotency_key: generateIdempotencyKey(),
            }
        }));
    },

    resetFormData: () => {
        if (get().status === 'processing') {
            return;
        }
        set({
            formData: {
                idempotency_key: generateIdempotencyKey(),
                amount: '',
                method: 'MWALLET',
                mobile_number: '',
                cnic_last_six: '',
            }
        });
    },
}));
