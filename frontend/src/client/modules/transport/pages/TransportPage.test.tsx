import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { createMemoryRouter, RouterProvider } from 'react-router-dom';
import { TransportPage } from './TransportPage';
import { useTransportStore } from '../store';
import { useAuthStore } from '@/shared/stores/authStore';
import type { ActiveHold, QuotaResponse, Trip } from '../validators';

const apiMocks = vi.hoisted(() => ({
    getWeeklySummary: vi.fn(),
    getQuota: vi.fn(),
    getActiveHolds: vi.fn(),
    releaseAllActiveHolds: vi.fn(),
    holdSeats: vi.fn(),
    confirmBatch: vi.fn(),
    getUserTickets: vi.fn(),
    cancelTicket: vi.fn(),
}));

vi.mock('../api', () => apiMocks);

vi.mock('sonner', () => ({
    toast: {
        success: vi.fn(),
        error: vi.fn(),
        info: vi.fn(),
    },
}));

vi.mock('@/lib/toast', () => ({
    toast: {
        success: vi.fn(),
        error: vi.fn(),
        info: vi.fn(),
    },
}));

vi.mock('../components/RouteGrid', () => ({
    RouteGrid: () => <div>Route grid</div>,
}));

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
    TURNSTILE_HOLD_ACTION: 'hold',
    TURNSTILE_CONFIRM_BOOKING_ACTION: 'confirm_booking',
}));

const tripId = '11111111-1111-4111-8111-111111111111';
const holdId = '22222222-2222-4222-8222-222222222222';
const routeId = '33333333-3333-4333-8333-333333333333';
const pickupId = '44444444-4444-4444-8444-444444444444';
const dropoffId = '55555555-5555-4555-8555-555555555555';

const trip: Trip = {
    id: tripId,
    route_id: routeId,
    route_name: 'Campus to City',
    direction: 'OUTBOUND',
    bus_type: 'STUDENT',
    departure_time: '2099-01-01T10:00:00Z',
    booking_opens_at: '2098-12-01T00:00:00Z',
    booking_closes_at: '2099-01-01T09:00:00Z',
    status: 'OPEN',
    available_seats: 10,
    total_capacity: 40,
    base_price: 100,
    stops: [
        { stop_id: pickupId, stop_name: 'GIKI', sequence: 1 },
        { stop_id: dropoffId, stop_name: 'City', sequence: 2 },
    ],
};

const hold: ActiveHold = {
    id: holdId,
    trip_id: tripId,
    expires_at: '2099-01-01T09:30:00Z',
    direction: 'OUTBOUND',
    route_name: 'Campus to City',
};

const quota: QuotaResponse = {
    outbound: { limit: 2, used: 0, remaining: 2 },
    inbound: { limit: 2, used: 0, remaining: 2 },
};

function seedBookingState() {
    useAuthStore.setState({
        user: {
            id: 'student-1',
            name: 'Test Student',
            email: 'student@example.com',
            user_type: 'STUDENT',
        },
        initialized: true,
    });

    useTransportStore.setState({
        allTrips: [trip],
        quota,
        activeHolds: [hold],
        loading: false,
        initialized: true,
        error: null,
        direction: 'OUTBOUND',
        isRoundTrip: false,
        outboundSelection: {
            tripId,
            ticketCount: 1,
            pickupId,
            dropoffId,
        },
        returnSelection: null,
        passengers: {
            [holdId]: { name: 'Test Student', relation: 'SELF' },
        },
    });
}

function renderTransportPage() {
    const router = createMemoryRouter(
        [
            { path: '/transport', element: <TransportPage /> },
            { path: '/tickets', element: <div>Tickets destination</div> },
            { path: '/account', element: <div>Account destination</div> },
        ],
        { initialEntries: ['/transport'] }
    );

    render(<RouterProvider router={router} />);
    return router;
}

async function completeTurnstileChallenges() {
    const challengeButtons = await screen.findAllByRole('button', { name: 'Simulate challenge' });
    for (const button of challengeButtons) {
        fireEvent.click(button);
    }
}

describe('TransportPage booking navigation', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        vi.stubEnv('VITE_TURNSTILE_SITE_KEY', '1x00000000000000000000AA');
        seedBookingState();
        apiMocks.getWeeklySummary.mockResolvedValue([trip]);
        apiMocks.getQuota.mockResolvedValue(quota);
        apiMocks.getActiveHolds.mockResolvedValue([hold]);
        apiMocks.confirmBatch.mockResolvedValue({
            tickets: [{ ticket_id: '66666666-6666-4666-8666-666666666666', status: 'CONFIRMED' }],
        });
        apiMocks.getUserTickets.mockResolvedValue([]);
    });

    afterEach(() => {
        cleanup();
        vi.unstubAllEnvs();
        useTransportStore.getState().resetBookingFlow();
        useTransportStore.setState({
            allTrips: [],
            quota: null,
            activeHolds: [],
            initialized: false,
            loading: false,
        });
        useAuthStore.setState({ user: null });
    });

    it('still blocks accidental navigation while a booking hold is active', async () => {
        const router = renderTransportPage();

        await screen.findByRole('button', { name: 'Continue' });
        await router.navigate('/tickets');

        expect(await screen.findByText('Abandon Booking?')).toBeTruthy();
        expect(router.state.location.pathname).toBe('/transport');
        expect(screen.queryByText('Tickets destination')).toBeNull();
    });

    it('navigates to /tickets after a successful booking even if the data refresh fails', async () => {
        apiMocks.confirmBatch.mockImplementation(async () => {
            apiMocks.getWeeklySummary.mockRejectedValue(new Error('refresh failed'));
            apiMocks.getQuota.mockRejectedValue(new Error('refresh failed'));
            apiMocks.getActiveHolds.mockRejectedValue(new Error('refresh failed'));
            return {
                tickets: [{ ticket_id: '66666666-6666-4666-8666-666666666666', status: 'CONFIRMED' }],
            };
        });

        const router = renderTransportPage();

        fireEvent.click(await screen.findByRole('button', { name: 'Continue' }));
        await screen.findByRole('button', { name: 'Confirm' });
        await completeTurnstileChallenges();

        const confirmButton = screen.getByRole('button', { name: 'Confirm' });
        await waitFor(() => expect((confirmButton as HTMLButtonElement).disabled).toBe(false));
        fireEvent.click(confirmButton);

        await waitFor(() => {
            expect(router.state.location.pathname).toBe('/tickets');
        });
        expect(apiMocks.confirmBatch).toHaveBeenCalledWith(
            expect.objectContaining({ turnstile_token: 'mock-booking-token' })
        );
        expect(await screen.findByText('Tickets destination')).toBeTruthy();
        expect(screen.queryByText('Abandon Booking?')).toBeNull();
        expect(useTransportStore.getState().activeHolds).toHaveLength(1);
    });
});
