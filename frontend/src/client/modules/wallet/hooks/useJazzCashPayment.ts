import { useEffect, useCallback, useMemo } from 'react';
import { isPaymentInProgress, useWalletModuleStore } from '../store';
import { topUp, getTransactionStatus, getTransactionStatusByKey, type TopUpResult } from '../api';
import { extractAPIError, getErrorMessage, PaymentErrorCode } from '@/lib/errors';
import { TopUpRequest } from '../types';
import { topUpRequestSchema } from '../validators';

export const JAZZCASH_PAYMENT_TIMEOUT_SECONDS = 180;
const JAZZCASH_URGENT_PHASE_SECONDS = 60;
const POLL_INTERVAL_MS = 1000;
const SLOW_POLL_INTERVAL_MS = 10000;
// The first lookup can run before a request that is still in transit has been recorded.
const NOT_FOUND_LOOKUPS = 2;
const NOT_FOUND_MESSAGE = 'We could not find this payment, so it was not started. Please try again.';

// Only a refusal proves that nothing was charged. A lost response, a timeout or a server
// error can all follow a payment that went through.
export const isDefinitiveRefusal = (error: unknown) => {
    const { code, statusCode } = extractAPIError(error);
    return code === PaymentErrorCode.TOPUPS_UNAVAILABLE
        || (statusCode >= 400 && statusCode < 500 && statusCode !== 408);
};

const failPayment = (message: string) => {
    const { setStatus, setErrorMessage } = useWalletModuleStore.getState();
    setErrorMessage(message);
    setStatus('failed');
};

// The key stays fixed while a payment is open and changes when another account signs in, so
// it tells whether a late response still belongs to the payment on screen.
const isCurrentPayment = (key: string) =>
    useWalletModuleStore.getState().formData.idempotency_key === key;

// PENDING and UNKNOWN both leave the payment open.
const applyResult = (result: TopUpResult) => {
    const { txnRefNo, setStatus, setTxnRefNo, fetchBalance } = useWalletModuleStore.getState();
    if (result.status === 'SUCCESS') {
        setStatus('success');
        fetchBalance();
    } else if (result.status === 'FAILED') {
        setTxnRefNo(result.txn_ref_no || null);
        failPayment(result.message || 'Transaction failed');
    } else {
        if (result.txn_ref_no && result.txn_ref_no !== txnRefNo) setTxnRefNo(result.txn_ref_no);
        if (result.credit_pending) setStatus('crediting');
        else if (!result.txn_ref_no) setStatus('confirming');
    }
};

export const useJazzCashPayment = (amount: number, phoneNumber: string, cnicLast6: string) => {

    const {
        formData,
        status,
        timeLeft,
        approvalDeadline,
        txnRefNo,
        errorMessage,
        setStatus,
        setTimeLeft,
        setApprovalDeadline,
        setErrorMessage,
        renewIdempotencyKey,
        resetPaymentState: reset
    } = useWalletModuleStore();

    const paymentKey = formData.idempotency_key;

    // --- Derived State for UI ---

    // 1. Determine if we are in the "Hurry Up" phase (last 60 seconds)
    const isUrgentPhase = timeLeft <= JAZZCASH_URGENT_PHASE_SECONDS;

    // 2. Logic to hide the timer during the buffer, show it only for the urgent phase
    const showTimer = status === 'processing' && isUrgentPhase;

    // 3. Dynamic Message based on the phase
    const statusMessage = useMemo(() => {
        if (status !== 'processing') return '';

        if (!isUrgentPhase) {
            return "Request is sent. Please approve the payment request by entering your MPIN in the JazzCash app.";
        } else {
            return "Please hurry up and approve the payment!";
        }
    }, [status, isUrgentPhase]);

    const initiatePayment = useCallback(async () => {
        if (isPaymentInProgress(useWalletModuleStore.getState().status)) return;

        const request: TopUpRequest = {
            idempotency_key: formData.idempotency_key,
            amount: parseFloat(formData.amount),
            method: formData.method,
            phone_number: formData.mobile_number,
            cnic_last6: formData.cnic_last_six,
        };
        reset();

        // Checked before sending, so that any later parse error means a bad response.
        const validation = topUpRequestSchema.safeParse(request);
        if (!validation.success) {
            failPayment(getErrorMessage(validation.error));
            return;
        }

        // IMMEDIATELY show the "Payment Request Sent" state
        setTimeLeft(JAZZCASH_PAYMENT_TIMEOUT_SECONDS);
        setApprovalDeadline(Date.now() + JAZZCASH_PAYMENT_TIMEOUT_SECONDS * 1000);
        setStatus('processing');

        // The request outlives this page: leaving must not cancel a payment midway.
        try {
            const result = await topUp(request);
            if (!isCurrentPayment(request.idempotency_key)) return;

            if (result.redirect && result.status !== 'SUCCESS') {
                const url = result.redirect.startsWith('/') ? window.location.origin + result.redirect : result.redirect;
                window.location.assign(url);
                return;
            }
            applyResult(result);
        } catch (err: unknown) {
            if (!isCurrentPayment(request.idempotency_key)) return;
            if (isDefinitiveRefusal(err)) {
                failPayment(getErrorMessage(err));
                return;
            }
            // Shown only if the backend turns out to have no record of the payment.
            if (extractAPIError(err).statusCode >= 500) setErrorMessage(getErrorMessage(err));
            setStatus('confirming');
        }
    }, [formData, reset, setApprovalDeadline, setErrorMessage, setStatus, setTimeLeft]);

    // Only a payment the backend has on record as failed gets a new key, because the old key
    // would return that same failure. Every other failure has no reference and keeps its key,
    // so that a request which did arrive cannot be charged twice.
    const retry = useCallback(() => {
        if (txnRefNo) renewIdempotencyKey();
        reset();
    }, [txnRefNo, renewIdempotencyKey, reset]);

    // Countdown. The deadline is absolute, so time spent away from this page counts.
    useEffect(() => {
        if (status !== 'processing') return;

        const tick = () => {
            const left = Math.max(0, Math.ceil((approvalDeadline - Date.now()) / 1000));
            setTimeLeft(left);
            // The approval window is over, but the payment may still have gone through.
            if (left === 0) setStatus('confirming');
        };
        tick();
        const interval = setInterval(tick, 1000);
        return () => clearInterval(interval);
    }, [status, approvalDeadline, setStatus, setTimeLeft]);

    // The only polling loop. It follows the store, so it resumes after returning to this page.
    // Without a reference, 'processing' means the first request is still running.
    useEffect(() => {
        if (!isPaymentInProgress(status) || (!txnRefNo && status !== 'confirming')) return;

        const interval = status === 'processing' ? POLL_INTERVAL_MS : SLOW_POLL_INTERVAL_MS;
        // The store changes at once, but React runs the cleanup below slightly later.
        let stopped = false;
        const isStale = () => stopped || !isCurrentPayment(paymentKey);
        let notFound = 0;

        const poll = async () => {
            try {
                const result = txnRefNo
                    ? await getTransactionStatus(txnRefNo)
                    : await getTransactionStatusByKey(paymentKey);
                if (isStale()) return;
                applyResult(result);
            } catch (err) {
                if (isStale()) return;
                if (!txnRefNo && extractAPIError(err).code === PaymentErrorCode.TRANSACTION_NOT_FOUND) {
                    notFound += 1;
                    if (notFound >= NOT_FOUND_LOOKUPS) {
                        failPayment(useWalletModuleStore.getState().errorMessage || NOT_FOUND_MESSAGE);
                        return;
                    }
                }
                // Otherwise ignore poll errors, wait for next cycle
            }
            timer = setTimeout(poll, interval);
        };

        let timer = setTimeout(poll, txnRefNo ? interval : 0);
        return () => {
            stopped = true;
            clearTimeout(timer);
        };
    }, [status, txnRefNo, paymentKey]);

    return {
        status,
        timeLeft,
        txnRefNo,
        errorMessage,
        initiatePayment,
        retry,
        // New helper props for your UI
        statusMessage,
        showTimer
    };
};
