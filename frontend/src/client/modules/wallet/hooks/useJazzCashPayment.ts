import { useEffect, useCallback, useRef, useMemo, useState } from 'react';
import { useWalletModuleStore } from '../store';
import { topUp, getTransactionStatus } from '../api';
import { getErrorMessage } from '@/lib/errors';
import { TopUpRequest } from '../types';
import {
    INITIATION_UNCERTAIN_MESSAGE,
    MWALLET_TOPUP_TIMEOUT_MS,
    isTopUpInitiationTimeout,
    pollFailureMessage,
    resolveInitiationAction,
    resolvePollAction,
} from './jazzCashInitiation';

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
        fetchBalance,
        resetPaymentState: reset
    } = useWalletModuleStore();

    const timerIntervalRef = useRef<NodeJS.Timeout | null>(null);
    const pollTimeoutRef = useRef<NodeJS.Timeout | null>(null);
    const abortControllerRef = useRef<AbortController | null>(null);
    const isActive = useRef(false);
    const [initiationUncertain, setInitiationUncertain] = useState(false);

    // --- Derived State for UI ---

    // 1. Determine if we are in the "Hurry Up" phase (last 60 seconds)
    const isUrgentPhase = timeLeft <= JAZZCASH_URGENT_PHASE_SECONDS;

    // 2. Logic to hide the timer during the buffer, show it only for the urgent phase
    const showTimer = status === 'processing' && isUrgentPhase;

    // 3. Dynamic Message based on the phase
    const statusMessage = useMemo(() => {
        if (status !== 'processing') return '';

        if (initiationUncertain) {
            return INITIATION_UNCERTAIN_MESSAGE;
        }

        if (!isUrgentPhase) {
            return "Request is sent. Please approve the payment request by entering your MPIN in the JazzCash app.";
        } else {
            return "Please hurry up and approve the payment!";
        }
    }, [status, isUrgentPhase, initiationUncertain]);


    const clearAllTimers = useCallback(() => {
        if (timerIntervalRef.current) clearInterval(timerIntervalRef.current);
        if (pollTimeoutRef.current) clearTimeout(pollTimeoutRef.current);
        timerIntervalRef.current = null;
        pollTimeoutRef.current = null;

        if (abortControllerRef.current) {
            abortControllerRef.current.abort();
            abortControllerRef.current = null;
        }
    }, []);

    const handleSuccess = useCallback(() => {
        clearAllTimers();
        setStatus('success');
        fetchBalance();
    }, [clearAllTimers, setStatus, fetchBalance]);

    const handleFailure = useCallback((msg: string) => {
        if (msg === 'canceled' || msg === 'Canceled') return;

        clearAllTimers();
        setStatus('failed');
        setErrorMessage(msg);
    }, [clearAllTimers, setStatus, setErrorMessage]);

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
        if (pollTimeoutRef.current) return;

        const tick = async () => {
            pollTimeoutRef.current = null;

            const { status: currentStatus, txnRefNo: currentTxnRefNo } = useWalletModuleStore.getState();
            if (currentStatus !== 'processing' || !currentTxnRefNo) return;

            await pollOnce(currentTxnRefNo);

            const { status: nextStatus, txnRefNo: nextTxnRefNo } = useWalletModuleStore.getState();
            if (nextStatus === 'processing' && nextTxnRefNo) {
                pollTimeoutRef.current = setTimeout(tick, 1000);
            }
        };

        pollTimeoutRef.current = setTimeout(tick, 1000);
    }, [pollOnce]);

    const initiatePayment = async () => {
        if (isActive.current) return;

        abortControllerRef.current = new AbortController();
        isActive.current = true;

        reset();
        setInitiationUncertain(false);

        // IMMEDIATELY show the "Payment Request Sent" state
        setStatus('processing');

        setTimeLeft(JAZZCASH_PAYMENT_TIMEOUT_SECONDS);

        // Start countdown immediately
        timerIntervalRef.current = setInterval(() => {
            setTimeLeft((prev: number) => {
                if (prev <= 1) {
                    handleFailure("Payment timed out. Please try again.");
                    return 0;
                }
                return prev - 1;
            });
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
                    startPolling();
                    break;
                case 'initiation_uncertain':
                    setInitiationUncertain(true);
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
                setInitiationUncertain(true);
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
        return () => clearAllTimers();
    }, [clearAllTimers]);

    return {
        status,
        timeLeft,
        errorMessage,
        initiatePayment,
        reset,
        // New helper props for your UI
        statusMessage,
        showTimer
    };
};