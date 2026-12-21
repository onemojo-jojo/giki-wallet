import { forwardRef, useImperativeHandle, useRef } from 'react';
import { Turnstile, type TurnstileInstance } from '@marsidev/react-turnstile';

export const TURNSTILE_LOGIN_ACTION = 'login' as const;
export const TURNSTILE_SIGNUP_ACTION = 'signup' as const;
export const TURNSTILE_FORGOT_PASSWORD_ACTION = 'forgot_password' as const;
export const TURNSTILE_RESET_PASSWORD_ACTION = 'reset_password' as const;
export const TURNSTILE_TOPUP_ACTION = 'topup' as const;
export const TURNSTILE_HOLD_ACTION = 'hold' as const;
export const TURNSTILE_CONFIRM_BOOKING_ACTION = 'confirm_booking' as const;

export type LoginTurnstileHandle = {
    reset: () => void;
};

type LoginTurnstileProps = {
    siteKey: string;
    action?: string;
    unavailableMessage?: string;
    onToken: (token: string) => void;
    onExpired: () => void;
    onError: () => void;
};

export const LoginTurnstile = forwardRef<LoginTurnstileHandle, LoginTurnstileProps>(
    function LoginTurnstile({
        siteKey,
        action = TURNSTILE_LOGIN_ACTION,
        unavailableMessage = 'Security verification is not configured. Contact support.',
        onToken,
        onExpired,
        onError,
    }, ref) {
        const turnstileRef = useRef<TurnstileInstance>(null);

        useImperativeHandle(ref, () => ({
            reset: () => {
                onExpired();
                turnstileRef.current?.reset();
            },
        }));

        if (!siteKey) {
            return (
                <p className="text-sm text-red-600" role="alert">
                    {unavailableMessage}
                </p>
            );
        }

        return (
            <div className="flex justify-center w-full" aria-label="Security verification">
                <Turnstile
                    ref={turnstileRef}
                    siteKey={siteKey}
                    options={{
                        action,
                        appearance: 'always',
                        theme: 'light',
                        size: 'flexible',
                    }}
                    onSuccess={onToken}
                    onExpire={onExpired}
                    onError={onError}
                />
            </div>
        );
    }
);
