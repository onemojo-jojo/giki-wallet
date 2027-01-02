
import { useState, useEffect, useCallback } from 'react';
import { useNavigate } from 'react-router-dom';
import { ArrowLeft } from 'lucide-react';
import { Button } from '@/shared/components/ui/button';
import { Input } from '@/shared/components/ui/Input';
import { PaymentMethodSelector } from '../components/PaymentMethodSelector';
import { toast } from '@/lib/toast';
import { topUp } from '../api';
import { extractAPIError, getErrorMessage } from '@/lib/errors';
import { TopUpRequest } from '../types';
import JazzCashPayment from '../components/JazzCashPayment';
import { JazzCashDownBanner } from '../components/JazzCashDownBanner';
import { useJazzCashDown } from '../hooks/useJazzCashDown';
import { isDefinitiveRefusal } from '../hooks/useJazzCashPayment';
import { topUpRequestSchema } from '../validators';
import { Modal } from '@/shared/components/ui/Modal';
import { forgetCardTopUp, isPaymentInProgress, keepCardTopUp, useWalletModuleStore } from '../store';
import axios from '@/lib/axios';
import { type APIResponse } from '@/lib/errors';
import { getAuthSessionGeneration, isAuthSessionGenerationCurrent } from '@/shared/session/authSessionGeneration';

type PaymentMethod = 'jazzcash' | 'card';

// These refusals come before the backend looks the payment up, so an earlier attempt with the
// same key may still exist.
const isRefusedBeforeLookup = (error: unknown) => [401, 403, 429].includes(extractAPIError(error).statusCode);

const TopUpPage = () => {
    const navigate = useNavigate();
    const [isLoading, setIsLoading] = useState(false);
    const [isConfirmingNew, setIsConfirmingNew] = useState(false);
    const [maxLimit, setMaxLimit] = useState<number>(800); // Default fallback

    useEffect(() => {
        const fetchLimit = async () => {
            try {
                const { data } = await axios.get<{ max_limit_paisa: number }>('/payment/limit');
                setMaxLimit(data.max_limit_paisa / 100);
            } catch (err) {
                console.error("Failed to fetch top-up limit", err);
            }
        };
        fetchLimit();
    }, []);

    const {
        balance,
        fetchBalance,
        formData,
        isCardTopUpOpen,
        status,
        setAmount,
        setMobileNumber,
        setCnicLastSix,
        setMethod,
        renewIdempotencyKey,
        openTopUpForm
    } = useWalletModuleStore();

    const { isJazzCashDown, refetch: refetchJazzCashDown } = useJazzCashDown();
    // A payment that was already submitted stays on screen until it resolves.
    const hasStartedPayment = formData.method === 'MWALLET' && status !== 'idle';

    // A stale page can still submit; pick up the outage as soon as the backend refuses.
    const handlePaymentFailure = useCallback(() => {
        refetchJazzCashDown();
    }, [refetchJazzCashDown]);

    useEffect(() => {
        fetchBalance();
    }, [fetchBalance]);

    // Start with an empty form or an open card top-up, unless a payment is open or finished while the user was away.
    // Leaving clears a finished payment, because the user has seen its result by then.
    useEffect(() => {
        if (useWalletModuleStore.getState().status === 'idle') openTopUpForm();
        return () => {
            const { status, resetPaymentState } = useWalletModuleStore.getState();
            if (!isPaymentInProgress(status)) resetPaymentState();
        };
    }, [openTopUpForm]);

    // Scroll to top on page load (fixes mobile auto-scroll issue)
    useEffect(() => {
        // Clear any URL hash that might cause scroll
        if (window.location.hash) {
            window.history.replaceState(null, '', window.location.pathname);
        }
        
        // Scroll to top after a brief delay to ensure DOM is ready
        const timer = setTimeout(() => {
            window.scrollTo({ top: 0, behavior: 'instant' });
        }, 0);
        
        return () => clearTimeout(timer);
    }, []);

    const handleCardPayment = async () => {
        if (!formData.amount) {
            toast.error('Please enter an amount');
            return;
        }

        const amount = parseFloat(formData.amount);
        // An open top-up may already be in this balance, so a retry of it must reach the backend.
        if (!isCardTopUpOpen && balance + amount > maxLimit) {
            toast.error(`Top-up would exceed maximum allowed wallet balance of RS ${maxLimit}`);
            return;
        }

        const request: TopUpRequest = {
            idempotency_key: formData.idempotency_key,
            amount,
            method: 'CARD',
        };
        // Checked before the form is locked, because an invalid request is never sent.
        const validation = topUpRequestSchema.safeParse(request);
        if (!validation.success) {
            toast.error(getErrorMessage(validation.error));
            return;
        }

        // The payment page is public and credits whoever started the top-up, so a reply that
        // arrives after the session changes must not send the next user there.
        const session = getAuthSessionGeneration();
        keepCardTopUp(formData);
        setIsLoading(true);
        try {
            const result = await topUp(request);
            if (!isAuthSessionGenerationCurrent(session)) return;

            // A retry can find the original payment already decided.
            if (result.status === 'SUCCESS') {
                forgetCardTopUp();
                openTopUpForm();
                fetchBalance();
                toast.success('Payment successful. Your wallet has been topped up.');
            } else if (result.status === 'FAILED') {
                // The old key would only return this same failure.
                forgetCardTopUp();
                renewIdempotencyKey();
                toast.error(result.message || 'Transaction failed');
            } else if (result.redirect && !result.credit_pending) {
                toast.info('Redirecting to payment gateway...');
                window.location.href = result.redirect;
            } else {
                toast.info(result.message || 'Payment is still being processed. Please check again shortly.');
            }
        } catch (error) {
            if (!isAuthSessionGenerationCurrent(session)) return;
            console.error('Payment error:', error);
            if (isDefinitiveRefusal(error) && !isRefusedBeforeLookup(error)) forgetCardTopUp();
            const errorMessage = getErrorMessage(error);
            toast.error(errorMessage);
            handlePaymentFailure();
        } finally {
            setIsLoading(false);
        }
    };

    const startNewTopUp = () => {
        setIsConfirmingNew(false);
        forgetCardTopUp();
        openTopUpForm();
    };

    return (
        <div className="max-w-xl mx-auto pt-4 pb-20 md:pb-6">
            <div className="flex items-center gap-3 mb-4">
                <Button variant="ghost" size="icon" className="rounded-lg" onClick={() => navigate(-1)}>
                    <ArrowLeft className="w-5 h-5" />
                </Button>
                <h1 className="text-xl font-bold text-gray-900">Top Up</h1>
            </div>

            {isJazzCashDown && <JazzCashDownBanner />}

            {(!isJazzCashDown || hasStartedPayment) && <div className="bg-white rounded-2xl p-4 md:p-6 border border-gray-200">
                <fieldset disabled={isPaymentInProgress(status) || isCardTopUpOpen} className="min-w-0">
                {/* Payment Method Selection */}
                {!isJazzCashDown && <PaymentMethodSelector
                    paymentMethod={formData.method === 'MWALLET' ? 'jazzcash' : 'card'}
                    onPaymentMethodChange={(method) => setMethod(method === 'jazzcash' ? 'MWALLET' : 'CARD')}
                />}

                {/* Simplified Form */}
                {!isJazzCashDown && <div className="space-y-3 mb-4">
                    <Input
                        label="Amount (RS)"
                        type="number"
                        min="1"
                        step="1"
                        value={formData.amount}
                        onChange={(e) => setAmount(e.target.value)}
                        placeholder="Enter amount"
                        className="bg-white border-gray-300"
                    />
                    <p className="text-xs text-gray-500">
                        Max balance: RS {maxLimit}
                    </p>

                    {formData.method === 'MWALLET' && (
                        <>
                            <Input
                                label="Mobile Number"
                                type="tel"
                                value={formData.mobile_number}
                                onChange={(e) => setMobileNumber(e.target.value.replace(/\D/g, ''))}
                                placeholder="03XX-XXXXXXX"
                                maxLength={11}
                                className="bg-white border-gray-300"
                            />

                            <Input
                                label="Last 6 Digits of CNIC"
                                type="text"
                                value={formData.cnic_last_six}
                                onChange={(e) => setCnicLastSix(e.target.value.replace(/\D/g, '').slice(0, 6))}
                                placeholder="XXXXXX"
                                maxLength={6}
                                className="bg-white border-gray-300"
                            />
                        </>
                    )}
                </div>}
                </fieldset>

                {/* Payment Content */}
                {formData.method === 'MWALLET' ? (
                    <JazzCashPayment
                        amount={parseFloat(formData.amount) || 0}
                        phoneNumber={formData.mobile_number}
                        cnicLast6={formData.cnic_last_six}
                        maxLimit={maxLimit}
                        currentBalance={balance}
                        onFailure={handlePaymentFailure}
                    />
                ) : (<>
                    {isCardTopUpOpen && !isLoading && (
                        <p role="status" className="mb-3 text-sm text-gray-600">
                            We don't know the result of this top-up yet. Press Proceed to Payment to check it or continue paying.
                        </p>
                    )}
                    <Button
                        onClick={handleCardPayment}
                        disabled={isLoading || !formData.amount}
                        className="w-full font-semibold py-4 rounded-xl"
                    >
                        {isLoading ? 'Processing...' : 'Proceed to Payment'}
                    </Button>
                    {isCardTopUpOpen && !isLoading && (
                        <Button variant="ghost" onClick={() => setIsConfirmingNew(true)} className="w-full mt-2">
                            Start a new top-up
                        </Button>
                    )}
                </>)}
            </div>}

            <Modal
                isOpen={isConfirmingNew && isCardTopUpOpen}
                onClose={() => setIsConfirmingNew(false)}
                title="Start a new top-up?"
                size="sm"
                footer={
                    <div className="flex gap-3">
                        <Button variant="outline" className="flex-1" onClick={() => setIsConfirmingNew(false)}>
                            Keep this top-up
                        </Button>
                        <Button className="flex-1" onClick={startNewTopUp}>Start new</Button>
                    </div>
                }
            >
                <p className="text-sm text-gray-600">
                    We don't know yet whether your last top-up went through. If you already entered your card
                    details, a new one could charge you twice. Check your balance first.
                </p>
            </Modal>
        </div>
    );
};
export default TopUpPage
