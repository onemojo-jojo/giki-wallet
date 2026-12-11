import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { cleanup, render, fireEvent, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { SignInPage } from './SignInPage';

const loginMock = vi.fn();

vi.mock('@/shared/stores/authStore', () => ({
    useAuthStore: () => ({
        login: loginMock,
        isLoading: false,
    }),
}));

vi.mock('../components/LoginTurnstile', () => ({
    LoginTurnstile: ({
        onToken,
    }: {
        onToken: (token: string) => void;
    }) => (
        <div data-testid="turnstile-widget">
            <button type="button" onClick={() => onToken('mock-turnstile-token')}>
                Simulate challenge
            </button>
        </div>
    ),
    TURNSTILE_LOGIN_ACTION: 'login',
}));

vi.mock('@/lib/toast', () => ({
    toast: {
        success: vi.fn(),
        error: vi.fn(),
    },
}));

function renderSignIn() {
    return render(
        <MemoryRouter>
            <SignInPage />
        </MemoryRouter>
    );
}

describe('SignInPage Turnstile', () => {
    beforeEach(() => {
        loginMock.mockReset();
        loginMock.mockResolvedValue(undefined);
        vi.stubEnv('VITE_TURNSTILE_SITE_KEY', '1x00000000000000000000AA');
    });

    afterEach(() => {
        cleanup();
        vi.unstubAllEnvs();
    });

    it('renders the Turnstile widget', () => {
        const view = renderSignIn();
        expect(view.getByTestId('turnstile-widget')).toBeTruthy();
    });

    it('disables submit until a token is received', () => {
        const view = renderSignIn();
        const submit = view.getByRole('button', { name: 'Sign In' });
        expect((submit as HTMLButtonElement).disabled).toBe(true);
    });

    it('includes turnstile_token in the login request after challenge', async () => {
        const view = renderSignIn();
        const form = view.container.querySelector('form');
        expect(form).toBeTruthy();

        fireEvent.change(form!.querySelector('input[name="email"]')!, { target: { value: 'u@giki.edu.pk' } });
        fireEvent.change(form!.querySelector('input[name="password"]')!, { target: { value: 'password123' } });
        fireEvent.click(view.getByRole('button', { name: 'Simulate challenge' }));

        const submit = view.getByRole('button', { name: 'Sign In' });
        await waitFor(() => expect((submit as HTMLButtonElement).disabled).toBe(false));

        fireEvent.click(submit);

        await waitFor(() =>
            expect(loginMock).toHaveBeenCalledWith({
                email: 'u@giki.edu.pk',
                password: 'password123',
                turnstile_token: 'mock-turnstile-token',
            })
        );
    });

    it('resets captcha after failed login', async () => {
        loginMock.mockRejectedValueOnce(new Error('Invalid password'));

        const view = renderSignIn();
        const form = view.container.querySelector('form');
        expect(form).toBeTruthy();

        fireEvent.change(form!.querySelector('input[name="email"]')!, { target: { value: 'u@giki.edu.pk' } });
        fireEvent.change(form!.querySelector('input[name="password"]')!, { target: { value: 'wrong' } });
        fireEvent.click(view.getByRole('button', { name: 'Simulate challenge' }));

        const submit = view.getByRole('button', { name: 'Sign In' });
        await waitFor(() => expect((submit as HTMLButtonElement).disabled).toBe(false));
        fireEvent.click(submit);

        await waitFor(() => expect(loginMock).toHaveBeenCalled());
        await waitFor(() => expect((submit as HTMLButtonElement).disabled).toBe(true));
    });

    it('keeps successful login path when captcha and credentials are valid', async () => {
        const view = renderSignIn();
        const form = view.container.querySelector('form');
        expect(form).toBeTruthy();

        fireEvent.change(form!.querySelector('input[name="email"]')!, { target: { value: 'u@giki.edu.pk' } });
        fireEvent.change(form!.querySelector('input[name="password"]')!, { target: { value: 'password123' } });
        fireEvent.click(view.getByRole('button', { name: 'Simulate challenge' }));

        const submit = view.getByRole('button', { name: 'Sign In' });
        await waitFor(() => expect((submit as HTMLButtonElement).disabled).toBe(false));
        fireEvent.click(submit);

        await waitFor(() => expect(loginMock).toHaveBeenCalledTimes(1));
    });
});