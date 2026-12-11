import { useMemo, useRef, useState } from 'react';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { Button } from '@/shared/components/ui/button';
import { Input } from '@/shared/components/ui/Input';
import { toast } from '@/lib/toast';
import { useAuthStore } from '@/shared/stores/authStore';
import { useForm } from 'react-hook-form';
import { zodResolver } from '@hookform/resolvers/zod';
import { signInSchema, type SignInFormData } from '../validators';
import { LoginTurnstile, type LoginTurnstileHandle } from '../components/LoginTurnstile';

export const SignInPage = () => {
    const turnstileSiteKey = import.meta.env.VITE_TURNSTILE_SITE_KEY ?? '';
    const navigate = useNavigate();
    const location = useLocation();
    const { login, isLoading } = useAuthStore();
    const turnstileRef = useRef<LoginTurnstileHandle>(null);
    const [turnstileToken, setTurnstileToken] = useState<string | null>(null);

    const redirectTo = useMemo(() => {
        const from = (location.state as { from?: { pathname?: string } } | null)?.from?.pathname;
        if (from) return from;

        const params = new URLSearchParams(location.search);
        const queryRedirect = params.get('redirect');
        if (queryRedirect) return queryRedirect;

        if (location.pathname.startsWith('/admin')) {
            return '/admin';
        }

        return '/';
    }, [location.search, location.state, location.pathname]);

    const {
        register,
        handleSubmit,
        formState: { errors },
    } = useForm<SignInFormData>({
        resolver: zodResolver(signInSchema),
        mode: 'onTouched',
        reValidateMode: 'onChange',
        defaultValues: { email: '', password: '' },
    });

    const clearTurnstile = () => {
        setTurnstileToken(null);
        turnstileRef.current?.reset();
    };

    const isCaptchaReady = Boolean(turnstileSiteKey && turnstileToken);
    const isSubmitting = isLoading;
    const submitDisabled = isSubmitting || !isCaptchaReady;

    const onSubmit = async (data: SignInFormData) => {
        if (!turnstileToken) {
            toast.error('Please complete the security check before signing in.');
            return;
        }

        try {
            await login({
                email: data.email.trim(),
                password: data.password,
                turnstile_token: turnstileToken,
            });
            toast.success('Signed in');
            navigate(redirectTo, { replace: true });
        } catch (e) {
            clearTurnstile();
            const msg = e instanceof Error ? e.message : 'Sign in failed. Please try again.';
            toast.error(msg);
        }
    };

    return (
        <div className="max-w-md mx-auto">
            <div className="bg-white rounded-2xl shadow-sm border border-gray-200 p-6 md:p-8">
                <div className="space-y-2 mb-6">
                    <h1 className="text-2xl font-bold text-gray-900">Sign In</h1>
                    <p className="text-sm text-gray-600">
                        New here?{' '}
                        <Link className="text-primary font-semibold hover:underline" to="/auth/sign-up">
                            Create an account
                        </Link>
                    </p>
                </div>

                <form className="space-y-4" onSubmit={handleSubmit(onSubmit)} noValidate>
                    <Input
                        label="Email"
                        type="email"
                        placeholder="you@giki.edu.pk"
                        autoComplete="email"
                        {...register('email')}
                        error={errors.email?.message}
                    />
                    <div className="space-y-1">
                        <Input
                            label="Password"
                            type="password"
                            placeholder="Enter your password"
                            autoComplete="current-password"
                            {...register('password')}
                            error={errors.password?.message}
                        />
                        <div className="text-right">
                            <Link
                                className="text-xs text-primary hover:underline font-medium"
                                to="/auth/forgot-password"
                            >
                                Forgot password?
                            </Link>
                        </div>
                    </div>

                    <LoginTurnstile
                        ref={turnstileRef}
                        siteKey={turnstileSiteKey}
                        onToken={(token) => setTurnstileToken(token)}
                        onExpired={() => setTurnstileToken(null)}
                        onError={() => {
                            setTurnstileToken(null);
                            toast.error('Security verification failed to load. Please try again.');
                        }}
                    />

                    <Button className="w-full font-semibold" disabled={submitDisabled} type="submit">
                        {isSubmitting ? 'Signing in...' : 'Sign In'}
                    </Button>
                </form>
            </div>
        </div>
    );
};