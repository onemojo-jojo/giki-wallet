import { useEffect, useCallback, useRef, useMemo } from 'react';
import { useWalletModuleStore } from '../store';
import { topUp, getTransactionStatus } from '../api';
import { getErrorMessage } from '@/lib/errors';
import { TopUpRequest, type PaymentUncertainReason } from '../types';
import {
    MWALLET_TOPUP_TIMEOUT_MS,
    isTopUpInitiationTimeout,
    pollFailureMessage,
    resolveInitiationAction,
    resolvePollAction,
    resolveUncertainStatusMessage,
    tickMpinCountdown,
} from './jazzCashInitiation';
import {
    clearJazzCashStatusPolling,
    scheduleJazzCashStatusPoll,
} from './jazzCashPolling';

export const JAZZCASH_PAYMENT_TIMEOUT_SECONDS = 180;
const JAZZCASH_URGENT_PHASE_SECONDS = 60;

export const useJazzCashPayment = (amount: number, phoneNumber: string, cnicLast6: string) => {

    const {
        formData,
        status,
        timeLeft,
        txnRefNo,
        errorMessage,
        setStatus,
        setTimeLeft,
        setTxnRefNo,
        setErrorMessage,
        paymentUncertainReason,
        setPaymentUncertainReason,
        fetchBalance,
        resetPaymentState,
    } = useWalletModuleStore();

    const timerIntervalRef = useRef<NodeJS.Timeout | null>(null);
    const abortControllerRef = useRef<AbortController | null>(null);
    const isActive = useRef(false);
    const isHookMountedRef = useRef(false);
    const startPollingRef = useRef<() => void>(() => undefined);
    const paymentOutcomeUncertain = paymentUncertainReason !== null;

    // --- Derived State for UI ---

    // 1. Determine if we are in the "Hurry Up" phase (last 60 seconds)
    const isUrgentPhase = timeLeft <= JAZZCASH_URGENT_PHASE_SECONDS;

    // 2. Logic to hide the timer during the buffer, show it only for the urgent phase
    const showTimer = status === 'processing' && isUrgentPhase && !paymentOutcomeUncertain;

    // 3. Dynamic Message based on the phase
    const statusMessage = useMemo(() => {
        if (status !== 'processing') return '';

        if (paymentUncertainReason) {
            return resolveUncertainStatusMessage(paymentUncertainReason);
        }

        if (!isUrgentPhase) {
            return "Request is sent. Please approve the payment request by entering your MPIN in the JazzCash app.";
        } else {
            return "Please hurry up and approve the payment!";
        }
    }, [status, isUrgentPhase, paymentUncertainReason]);


    const clearCountdownTimer = useCallback(() => {
        if (timerIntervalRef.current) clearInterval(timerIntervalRef.current);
        timerIntervalRef.current = null;
    }, []);

    const clearAllTimers = useCallback(() => {
        clearCountdownTimer();
        clearJazzCashStatusPolling();

        if (abortControllerRef.current) {
            abortControllerRef.current.abort();
            abortControllerRef.current = null;
        }
    }, [clearCountdownTimer]);

    const handleSuccess = useCallback(() => {
        setPaymentUncertainReason(null);
        clearAllTimers();
        setStatus('success');
        fetchBalance();
    }, [clearAllTimers, setPaymentUncertainReason, setStatus, fetchBalance]);

    const handleFailure = useCallback((msg: string) => {
        if (msg === 'canceled' || msg === 'Canceled') return;

        clearAllTimers();
        setPaymentUncertainReason(null);
        setStatus('failed');
        setErrorMessage(msg);
    }, [clearAllTimers, setPaymentUncertainReason, setStatus, setErrorMessage]);

    const safeReset = useCallback(() => {
        resetPaymentState();
    }, [resetPaymentState]);

    const pollOnce = useCallback(async (currentTxnRefNo: string) => {
        try {
            const result = await getTransactionStatus(currentTxnRefNo);
            const pollAction = resolvePollAction(result.status);
            if (pollAction === 'success') {
                handleSuccess();
            } else if (pollAction === 'failed') {
                handleFailure(pollFailureMessage(result.message));
            }
        } catch (err) {
            // Silently ignore poll errors, wait for next cycle
        }
    }, [handleSuccess, handleFailure]);

    const startPolling = useCallback(() => {
        const { status: currentStatus, txnRefNo: currentTxnRefNo } = useWalletModuleStore.getState();
        if (currentStatus !== 'processing' || !currentTxnRefNo) {
            return;
        }

        scheduleJazzCashStatusPoll(async () => {
            const { status: flowStatus, txnRefNo: ref } = useWalletModuleStore.getState();
            if (flowStatus !== 'processing' || !ref) {
                clearJazzCashStatusPolling();
                return;
            }

            await pollOnce(ref);
        });
    }, [pollOnce]);

    startPollingRef.current = startPolling;

    const markPaymentOutcomeUncertain = useCallback((reason: PaymentUncertainReason) => {
        clearCountdownTimer();
        setPaymentUncertainReason(reason);
        setTimeLeft(0);

        const { txnRefNo: currentTxnRefNo } = useWalletModuleStore.getState();
        if (currentTxnRefNo) {
            startPolling();
        }
    }, [clearCountdownTimer, setPaymentUncertainReason, setTimeLeft, startPolling]);

    const initiatePayment = async () => {
        if (isActive.current) return;

        const { status: currentFlowStatus } = useWalletModuleStore.getState();
        if (currentFlowStatus === 'processing') {
            return;
        }

        abortControllerRef.current = new AbortController();
        isActive.current = true;

        resetPaymentState();
        setPaymentUncertainReason(null);

        // IMMEDIATELY show the "Payment Request Sent" state
        setStatus('processing');

        setTimeLeft(JAZZCASH_PAYMENT_TIMEOUT_SECONDS);

        // Start countdown immediately
        timerIntervalRef.current = setInterval(() => {
            const prev = useWalletModuleStore.getState().timeLeft;
            const tick = tickMpinCountdown(prev);
            setTimeLeft(tick.next);
            if (tick.expired) {
                markPaymentOutcomeUncertain('mpin_window_expired');
            }
        }, 1000);

        try {
            const request: TopUpRequest = {
                idempotency_key: formData.idempotency_key,
                amount: parseFloat(formData.amount),
                method: formData.method,
                phone_number: formData.mobile_number,
                cnic_last6: formData.cnic_last_six
            };

            const result = await topUp(
                { ...request, timeout: MWALLET_TOPUP_TIMEOUT_MS },
                abortControllerRef.current.signal
            );

            const initiationAction = resolveInitiationAction(result);
            const hookStillMounted = isHookMountedRef.current;

            switch (initiationAction.type) {
                case 'success':
                    handleSuccess();
                    break;
                case 'redirect': {
                    const url = initiationAction.url.startsWith('/')
                        ? window.location.origin + initiationAction.url
                        : initiationAction.url;
                    window.location.assign(url);
                    break;
                }
                case 'continue_polling':
                    setTxnRefNo(initiationAction.txnRefNo);
                    if (hookStillMounted) {
                        startPolling();
                    }
                    break;
                case 'initiation_uncertain':
                    if (hookStillMounted) {
                        markPaymentOutcomeUncertain('initiation_timeout');
                    } else {
                        setPaymentUncertainReason('initiation_timeout');
                        setTimeLeft(0);
                    }
                    break;
                case 'failed':
                    handleFailure(initiationAction.message);
                    break;
            }
        } catch (err: unknown) {
            if (
                typeof err === 'object' &&
                err !== null &&
                (('code' in err && (err as { code?: string }).code === 'ERR_CANCELED') ||
                    ('name' in err && (err as { name?: string }).name === 'CanceledError'))
            ) {
                return;
            }
            if (isTopUpInitiationTimeout(err)) {
                if (isHookMountedRef.current) {
                    markPaymentOutcomeUncertain('initiation_timeout');
                } else {
                    clearCountdownTimer();
                    setPaymentUncertainReason('initiation_timeout');
                    setTimeLeft(0);
                }
                return;
            }
            handleFailure(getErrorMessage(err));
        } finally {
            isActive.current = false;
        }
    };

    // Auto-Wake on visibility change
    useEffect(() => {
        const handleVisibilityChange = () => {
            if (document.visibilityState === 'visible' && status === 'processing') {
                startPolling();
            }
        };
        document.addEventListener('visibilitychange', handleVisibilityChange);
        return () => document.removeEventListener('visibilitychange', handleVisibilityChange);
    }, [status, startPolling]);

    useEffect(() => {
        isHookMountedRef.current = true;

        return () => {
            isHookMountedRef.current = false;
            clearCountdownTimer();
            clearJazzCashStatusPolling();
        };
    }, [clearCountdownTimer]);

    // Resume polling when a txn reference appears while this hook instance is mounted
    // (e.g. stale initiation from a prior instance completes after remount).
    useEffect(() => {
        if (status === 'processing' && txnRefNo) {
            startPollingRef.current();
        }
    }, [status, txnRefNo]);

    return {
        status,
        timeLeft,
        errorMessage,
        initiatePayment,
        reset: safeReset,
        statusMessage,
        showTimer,
        paymentOutcomeUncertain,
    };
};