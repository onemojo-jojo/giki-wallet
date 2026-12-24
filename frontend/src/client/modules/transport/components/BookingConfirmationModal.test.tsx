import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { cleanup, render, fireEvent, waitFor } from '@testing-library/react';
import { BookingConfirmationModal } from './BookingConfirmationModal';

vi.mock('@/shared/modules/auth/components/LoginTurnstile', () => ({
    LoginTurnstile: ({
        onToken,
    }: {
        onToken: (token: string) => void;
    }) => (
        <div data-testid="turnstile-widget">
            <button type="button" onClick={() => onToken('mock-booking-token')}>
                Simulate challenge
            </button>
        </div>
    ),
    TURNSTILE_CONFIRM_BOOKING_ACTION: 'confirm_booking',
}));

vi.mock('@/lib/toast', () => ({
    toast: {
        success: vi.fn(),
        error: vi.fn(),
    },
}));

const baseProps = {
    isOpen: true,
    onClose: vi.fn(),
    confirming: false,
    outboundSummary: {
        route: 'Campus to City',
        when: 'Today',
        pickup: 'GIKI',
        dropoff: 'City',
        seats: 1,
        priceEach: 100,
    },
    returnSummary: null,
    outboundHolds: [{ hold_id: 'hold-1', expires_at: '2099-01-01T00:00:00Z' }],
    returnHolds: [],
    passengers: { 'hold-1': { name: 'Test Student', relation: 'SELF' as const } },
    onUpdatePassenger: vi.fn(),
    isStudent: true,
};

describe('BookingConfirmationModal Turnstile', () => {
    beforeEach(() => {
        vi.stubEnv('VITE_TURNSTILE_SITE_KEY', '1x00000000000000000000AA');
    });

    afterEach(() => {
        cleanup();
        vi.unstubAllEnvs();
    });

    it('renders the Turnstile widget before confirm', () => {
        const view = render(
            <BookingConfirmationModal {...baseProps} onConfirm={vi.fn()} />
        );
        expect(view.getByTestId('turnstile-widget')).toBeTruthy();
    });

    it('disables Confirm until a token is received', () => {
        const view = render(
            <BookingConfirmationModal {...baseProps} onConfirm={vi.fn()} />
        );
        const confirm = view.getByRole('button', { name: 'Confirm' });
        expect((confirm as HTMLButtonElement).disabled).toBe(true);
    });

    it('passes the turnstile token to onConfirm after challenge', async () => {
        const onConfirm = vi.fn().mockResolvedValue(undefined);
        const view = render(
            <BookingConfirmationModal {...baseProps} onConfirm={onConfirm} />
        );

        fireEvent.click(view.getByRole('button', { name: 'Simulate challenge' }));
        const confirm = view.getByRole('button', { name: 'Confirm' });
        await waitFor(() => expect((confirm as HTMLButtonElement).disabled).toBe(false));

        fireEvent.click(confirm);

        await waitFor(() => expect(onConfirm).toHaveBeenCalledWith('mock-booking-token'));
    });
});
