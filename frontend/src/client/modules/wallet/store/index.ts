import { create } from 'zustand';
import { getBalance, getHistory, topUp, getTransactionStatus, type ApiTransaction } from '../api';
import { type TopUpRequest } from '../types';
import { z } from 'zod';
import { topUpFormSchema } from '../validators';
import { registerUserScopedStoreReset } from '@/shared/session/userScopedStoreRegistry';
import { useAuthStore } from '@/shared/stores/authStore';

export type PaymentFlowStatus = 'idle' | 'initiating' | 'processing' | 'confirming' | 'crediting' | 'success' | 'failed';

// The outcome is still open, so the form and its idempotency key must not change.
export const isPaymentInProgress = (status: PaymentFlowStatus) =>
    status === 'processing' || status === 'confirming' || status === 'crediting';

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
    approvalDeadline: number;
    txnRefNo: string | null;
    errorMessage: string | null;

    // Actions
    setStatus: (status: PaymentFlowStatus) => void;
    setTimeLeft: (time: number | ((prev: number) => number)) => void;
    setApprovalDeadline: (deadline: number) => void;
    setTxnRefNo: (ref: string | null) => void;
    setErrorMessage: (msg: string | null) => void;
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
    renewIdempotencyKey: () => void;
    resetFormData: () => void;
    resetUserSessionState: () => void;
}

type WalletModuleStore = WalletState & PaymentState & TopUpFormState;

const generateIdempotencyKey = () => {
    return typeof crypto.randomUUID === 'function'
        ? crypto.randomUUID()
        : Math.random().toString(36).substring(2) + Date.now().toString(36);
};

let walletSessionGeneration = 0;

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
    approvalDeadline: 0,
    txnRefNo: null,
    errorMessage: null,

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
        const generation = walletSessionGeneration;
        set({ isDataLoading: true, dataError: null });
        try {
            const data = await getBalance();
            if (generation !== walletSessionGeneration) {
                return;
            }
            set({ balance: data.balance, currency: data.currency, isDataLoading: false });
        } catch (error: unknown) {
            if (generation !== walletSessionGeneration) {
                return;
            }
            const message = error instanceof Error ? error.message : 'Failed to fetch balance';
            set({ dataError: message, isDataLoading: false });
        }
    },

    fetchHistory: async () => {
        const generation = walletSessionGeneration;
        set({ isDataLoading: true, dataError: null });
        try {
            const data = await getHistory();
            if (generation !== walletSessionGeneration) {
                return;
            }
            set({ transactions: data, isDataLoading: false });
        } catch (error: unknown) {
            if (generation !== walletSessionGeneration) {
                return;
            }
            const message = error instanceof Error ? error.message : 'Failed to fetch history';
            set({ dataError: message, isDataLoading: false });
        }
    },

    // Payment UI Actions
    setStatus: (status) => set({ status }),
    setTimeLeft: (time) => set((state) => ({
        timeLeft: typeof time === 'function' ? time(state.timeLeft) : time
    })),
    setApprovalDeadline: (approvalDeadline) => set({ approvalDeadline }),
    setTxnRefNo: (txnRefNo) => set({ txnRefNo }),
    setErrorMessage: (errorMessage) => set({ errorMessage }),
    resetPaymentState: () => set({
        status: 'idle',
        timeLeft: 120,
        txnRefNo: null,
        errorMessage: null
    }),

    // TopUp Form Actions
    setAmount: (amount) => set((state) => ({
        formData: {
            ...state.formData,
            amount,
            // Regenerate idempotency key when amount changes
            idempotency_key: generateIdempotencyKey(),
        }
    })),

    setMobileNumber: (mobile_number) => set((state) => ({
        formData: {
            ...state.formData,
            mobile_number,
            // Regenerate idempotency key when mobile number changes
            idempotency_key: generateIdempotencyKey(),
        }
    })),

    setCnicLastSix: (cnic_last_six) => set((state) => ({
        formData: {
            ...state.formData,
            cnic_last_six,
            // Regenerate idempotency key when CNIC changes
            idempotency_key: generateIdempotencyKey(),
        }
    })),

    setMethod: (method) => set((state) => ({
        formData: {
            ...state.formData,
            method,
            // Regenerate idempotency key when payment method changes
            idempotency_key: generateIdempotencyKey(),
        }
    })),

    renewIdempotencyKey: () => set((state) => ({
        formData: { ...state.formData, idempotency_key: generateIdempotencyKey() }
    })),

    resetFormData: () => set({
        formData: {
            idempotency_key: generateIdempotencyKey(),
            amount: '',
            method: 'MWALLET',
            mobile_number: '',
            cnic_last_six: '',
        }
    }),

    resetUserSessionState: () => {
        walletSessionGeneration += 1;
        // Keep an open top-up and its idempotency key: if the same user signs in again, a new key
        // could charge them twice. The subscription below drops it when anyone else signs in.
        if (!isPaymentInProgress(get().status)) {
            get().resetPaymentState();
            get().resetFormData();
        }
        set({
            balance: 0,
            currency: 'PKR',
            transactions: [],
            isDataLoading: false,
            dataError: null,
        });
    },
}));

registerUserScopedStoreReset('wallet', () => {
    useWalletModuleStore.getState().resetUserSessionState();
});

// A top-up belongs to the account that started it, so drop it when someone else signs in.
let ownerId = useAuthStore.getState().user?.id;
useAuthStore.subscribe(({ user }) => {
    if (!user || user.id === ownerId) return;
    if (ownerId) {
        useWalletModuleStore.getState().resetPaymentState();
        useWalletModuleStore.getState().resetFormData();
    }
    ownerId = user.id;
});
