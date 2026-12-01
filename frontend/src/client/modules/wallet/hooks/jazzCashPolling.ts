/** Ensures at most one status-polling loop is active across hook mount/unmount cycles. */

import { useWalletModuleStore } from '../store';

let pollTimeoutId: ReturnType<typeof setTimeout> | null = null;
let pollSessionId = 0;

export function clearJazzCashStatusPolling(): void {
    pollSessionId += 1;
    if (pollTimeoutId) {
        clearTimeout(pollTimeoutId);
        pollTimeoutId = null;
    }
}

export function isJazzCashStatusPollingActive(): boolean {
    return pollTimeoutId !== null;
}

export function scheduleJazzCashStatusPoll(tick: () => void | Promise<void>): void {
    if (pollTimeoutId) {
        return;
    }

    const session = pollSessionId;

    const run = async () => {
        pollTimeoutId = null;
        if (session !== pollSessionId) {
            return;
        }

        await tick();

        if (session !== pollSessionId) {
            return;
        }

        const { status, txnRefNo } = useWalletModuleStore.getState();
        if (status === 'processing' && txnRefNo) {
            pollTimeoutId = setTimeout(run, 1000);
        }
    };

    pollTimeoutId = setTimeout(run, 1000);
}