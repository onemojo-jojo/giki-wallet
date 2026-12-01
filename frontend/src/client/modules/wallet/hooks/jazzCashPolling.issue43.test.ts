import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { useWalletModuleStore } from '../store';
import {
    clearJazzCashStatusPolling,
    isJazzCashPollTickInFlight,
    isJazzCashStatusPollingActive,
    scheduleJazzCashStatusPoll,
} from './jazzCashPolling';

describe('jazzCashPolling single-flight scheduler (issue #43)', () => {
    let resolveTickA!: () => void;
    let resolveTickB!: () => void;
    let concurrent = 0;
    let maxConcurrent = 0;

    const trackConcurrency = async (label: 'A' | 'B') => {
        concurrent += 1;
        maxConcurrent = Math.max(maxConcurrent, concurrent);
        await new Promise<void>((resolve) => {
            if (label === 'A') {
                resolveTickA = resolve;
            } else {
                resolveTickB = resolve;
            }
        });
        concurrent -= 1;
    };

    beforeEach(() => {
        vi.useFakeTimers();
        clearJazzCashStatusPolling();
        concurrent = 0;
        maxConcurrent = 0;
        useWalletModuleStore.setState({
            status: 'processing',
            txnRefNo: 'REF-SINGLE-FLIGHT',
        });
    });

    afterEach(() => {
        clearJazzCashStatusPolling();
        vi.clearAllTimers();
        vi.useRealTimers();
    });

    it('does not run overlapping ticks when scheduled during an in-flight request', async () => {
        scheduleJazzCashStatusPoll(() => trackConcurrency('A'));

        await vi.advanceTimersByTimeAsync(1000);
        await Promise.resolve();
        expect(isJazzCashPollTickInFlight()).toBe(true);
        expect(maxConcurrent).toBe(1);

        scheduleJazzCashStatusPoll(() => trackConcurrency('B'));

        expect(maxConcurrent).toBe(1);

        resolveTickA();
        await Promise.resolve();

        expect(maxConcurrent).toBe(1);
    });

    it('does not overlap when cleared and restarted during an in-flight request', async () => {
        scheduleJazzCashStatusPoll(() => trackConcurrency('A'));
        await vi.advanceTimersByTimeAsync(1000);
        await Promise.resolve();
        expect(isJazzCashPollTickInFlight()).toBe(true);
        expect(maxConcurrent).toBe(1);

        clearJazzCashStatusPolling();
        scheduleJazzCashStatusPoll(() => trackConcurrency('B'));

        expect(maxConcurrent).toBe(1);
        expect(isJazzCashStatusPollingActive()).toBe(true);

        resolveTickA();
        await Promise.resolve();
        await Promise.resolve();

        expect(maxConcurrent).toBe(1);
        expect(isJazzCashPollTickInFlight()).toBe(false);

        await vi.advanceTimersByTimeAsync(1000);
        await Promise.resolve();
        expect(isJazzCashPollTickInFlight()).toBe(true);
        expect(maxConcurrent).toBe(1);

        resolveTickB();
        await Promise.resolve();

        expect(maxConcurrent).toBe(1);
    });

    it('prevents an obsolete session from scheduling after it completes', async () => {
        scheduleJazzCashStatusPoll(() => trackConcurrency('A'));
        await vi.advanceTimersByTimeAsync(1000);
        await Promise.resolve();
        expect(maxConcurrent).toBe(1);

        clearJazzCashStatusPolling();
        useWalletModuleStore.setState({ status: 'processing', txnRefNo: 'REF-NEXT' });

        resolveTickA();
        await Promise.resolve();

        expect(pollTimeoutScheduled()).toBe(false);

        scheduleJazzCashStatusPoll(() => trackConcurrency('B'));
        await vi.advanceTimersByTimeAsync(1000);
        await Promise.resolve();
        expect(isJazzCashPollTickInFlight()).toBe(true);
        expect(maxConcurrent).toBe(1);

        resolveTickB();
        await Promise.resolve();
        expect(maxConcurrent).toBe(1);
    });
});

function pollTimeoutScheduled(): boolean {
    return isJazzCashStatusPollingActive() && !isJazzCashPollTickInFlight();
}