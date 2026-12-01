/** Ensures at most one status-polling loop is active across hook mount/unmount cycles. */

import { useWalletModuleStore } from '../store';

let pollTimeoutId: ReturnType<typeof setTimeout> | null = null;
let pollSessionId = 0;
let pollTickInFlight = false;
let pollPendingReschedule = false;
let activeTick: (() => void | Promise<void>) | null = null;

export function clearJazzCashStatusPolling(): void {
    pollSessionId += 1;
    pollPendingReschedule = false;
    if (pollTimeoutId) {
        clearTimeout(pollTimeoutId);
        pollTimeoutId = null;
    }
}

export function isJazzCashStatusPollingActive(): boolean {
    return pollTimeoutId !== null || pollTickInFlight;
}

function restartAfterStaleSessionIfRequested(): void {
    if (!pollPendingReschedule) {
        return;
    }
    pollPendingReschedule = false;
    if (activeTick) {
        scheduleJazzCashStatusPoll(activeTick);
    }
}

function maybeScheduleNextTick(session: number): void {
    if (session !== pollSessionId) {
        restartAfterStaleSessionIfRequested();
        return;
    }

    const { status, txnRefNo } = useWalletModuleStore.getState();
    if (status === 'processing' && txnRefNo) {
        pollTimeoutId = setTimeout(() => void runPollLoop(session), 1000);
    }
}

async function runPollLoop(session: number): Promise<void> {
    pollTimeoutId = null;
    if (session !== pollSessionId) {
        restartAfterStaleSessionIfRequested();
        return;
    }
    if (!activeTick) {
        return;
    }

    pollTickInFlight = true;
    try {
        await activeTick();
    } finally {
        pollTickInFlight = false;
    }

    if (session !== pollSessionId) {
        restartAfterStaleSessionIfRequested();
        return;
    }

    maybeScheduleNextTick(session);
}

export function scheduleJazzCashStatusPoll(tick: () => void | Promise<void>): void {
    activeTick = tick;

    if (pollTimeoutId !== null || pollTickInFlight) {
        pollPendingReschedule = true;
        return;
    }

    pollPendingReschedule = false;
    const session = pollSessionId;
    pollTimeoutId = setTimeout(() => void runPollLoop(session), 1000);
}

/** @internal Test helper: whether a poll HTTP tick is currently executing */
export function isJazzCashPollTickInFlight(): boolean {
    return pollTickInFlight;
}