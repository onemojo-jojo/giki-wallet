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
    // The form shows a card top-up without a known outcome, so it must not change.
    isCardTopUpOpen: boolean;

    // Actions
    setAmount: (amount: string) => void;
    setMobileNumber: (mobile: string) => void;
    setCnicLastSix: (cnic: string) => void;
    setMethod: (method: 'MWALLET' | 'CARD') => void;
    renewIdempotencyKey: () => void;
    resetFormData: () => void;
    openTopUpForm: () => void;
    resetUserSessionState: () => void;
}

type WalletModuleStore = WalletState & PaymentState & TopUpFormState;

const generateIdempotencyKey = () => {
    return typeof crypto.randomUUID === 'function'
        ? crypto.randomUUID()
        : Math.random().toString(36).substring(2) + Date.now().toString(36);
};

let walletSessionGeneration = 0;

type CardTopUp = Pick<TopUpFormData, 'idempotency_key' | 'amount'>;

// Card top-ups without a known outcome, by the account that started them. They stay out of the
// store so that another account never sees them.
const openCardTopUps = new Map<string, CardTopUp>();

const currentUserId = () => useAuthStore.getState().user?.id;

/** Call before sending, so that the key survives a sign-out while the request is in flight. */
export const keepCardTopUp = ({ idempotency_key, amount }: CardTopUp) => {
    const userId = currentUserId();
    if (!userId) return;
    openCardTopUps.set(userId, { idempotency_key, amount });
    useWalletModuleStore.setState({ isCardTopUpOpen: true });
};

/** Call once the outcome is known, or when the user chooses to leave it behind. */
export const forgetCardTopUp = () => {
    const userId = currentUserId();
    if (userId) openCardTopUps.delete(userId);
    useWalletModuleStore.setState({ isCardTopUpOpen: false });
};

// A changed request needs a new key. An unchanged one must keep its key, and so must an open
// card top-up, because a new key could charge the user twice.
const editForm = (
    { formData, isCardTopUpOpen }: TopUpFormState,
    change: Partial<TopUpFormData>
): Partial<TopUpFormState> => {
    const next = { ...formData, ...change };
    const fields = Object.keys(change) as (keyof TopUpFormData)[];
    if (isCardTopUpOpen || fields.every((field) => next[field] === formData[field])) return {};
    return { formData: { ...next, idempotency_key: generateIdempotencyKey() } };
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
    isCardTopUpOpen: false,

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
    setAmount: (amount) => set((state) => editForm(state, { amount })),
    setMobileNumber: (mobile_number) => set((state) => editForm(state, { mobile_number })),
    setCnicLastSix: (cnic_last_six) => set((state) => editForm(state, { cnic_last_six })),
    setMethod: (method) => set((state) => editForm(state, { method })),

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
        },
        isCardTopUpOpen: false,
    }),

    // An empty form, or the card top-up this account still has open, with its original key.
    openTopUpForm: () => {
        get().resetFormData();
        const open = openCardTopUps.get(currentUserId() ?? '');
        if (open) set((state) => ({
            formData: { ...state.formData, ...open, method: 'CARD' },
            isCardTopUpOpen: true,
        }));
    },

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
useAuthStore.subscribe(({ user }, previous) => {
    if (!user || user.id === previous.user?.id) return;
    const { resetPaymentState, openTopUpForm } = useWalletModuleStore.getState();
    if (ownerId && user.id !== ownerId) resetPaymentState();
    ownerId = user.id;
    if (useWalletModuleStore.getState().status === 'idle') openTopUpForm();
});
