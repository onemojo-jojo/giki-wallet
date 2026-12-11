import { forwardRef, useImperativeHandle, useRef } from 'react';
import { Turnstile, type TurnstileInstance } from '@marsidev/react-turnstile';

export const TURNSTILE_LOGIN_ACTION = 'login' as const;

export type LoginTurnstileHandle = {
    reset: () => void;
};

type LoginTurnstileProps = {
    siteKey: string;
    onToken: (token: string) => void;
    onExpired: () => void;
    onError: () => void;
};

export const LoginTurnstile = forwardRef<LoginTurnstileHandle, LoginTurnstileProps>(
    function LoginTurnstile({ siteKey, onToken, onExpired, onError }, ref) {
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
                    Sign-in security verification is not configured. Contact support.
                </p>
            );
        }

        return (
            <div className="flex justify-center w-full" aria-label="Security verification">
                <Turnstile
                    ref={turnstileRef}
                    siteKey={siteKey}
                    options={{
                        action: TURNSTILE_LOGIN_ACTION,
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