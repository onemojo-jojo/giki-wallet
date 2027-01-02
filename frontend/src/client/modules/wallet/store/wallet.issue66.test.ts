import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { useWalletModuleStore } from '@/client/modules/wallet/store';

const getBalance = vi.fn();

vi.mock('../api', () => ({
    getBalance: (...args: unknown[]) => getBalance(...args),
    getHistory: vi.fn(),
    topUp: vi.fn(),
    getTransactionStatus: vi.fn(),
}));

beforeEach(() => {
    getBalance.mockReset();
    useWalletModuleStore.setState({
        balance: 120,
        currency: 'PKR',
        transactions: [],
        isDataLoading: false,
        dataError: null,
    });
});

afterEach(() => {
    useWalletModuleStore.getState().resetUserSessionState();
});

describe('wallet store stale request guard (Issue #66)', () => {
    it('does not repopulate balance after sign-out reset while fetchBalance is pending', async () => {
        let resolveBalance!: (value: { balance: number; currency: string }) => void;
        getBalance.mockImplementation(
            () =>
                new Promise((resolve) => {
                    resolveBalance = resolve;
                })
        );

        const fetchPromise = useWalletModuleStore.getState().fetchBalance();

        useWalletModuleStore.getState().resetUserSessionState();
        expect(useWalletModuleStore.getState().balance).toBe(0);

        resolveBalance({ balance: 999, currency: 'PKR' });
        await fetchPromise;

        expect(useWalletModuleStore.getState().balance).toBe(0);
    });
});