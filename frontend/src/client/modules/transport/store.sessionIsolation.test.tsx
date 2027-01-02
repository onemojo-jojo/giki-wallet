import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { act, cleanup, render, screen } from '@testing-library/react';
import { useAuthStore } from '@/shared/stores/authStore';
import * as authApi from '@/shared/modules/auth/api';
import { TicketsPage } from './pages/TicketsPage';
import { useTransportStore } from './store';
import * as transportApi from './api';
import type { ActiveHold, MyTicket, QuotaResponse } from './validators';

// Real auth store, transport store and page: only the network layer is mocked.
vi.mock('@/shared/modules/auth/api', async (importOriginal) => ({
    ...(await importOriginal<typeof authApi>()),
    signIn: vi.fn(),
    signOut: vi.fn(),
    refreshToken: vi.fn(),
}));
vi.mock('./api');
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const makeTicket = (overrides: Partial<MyTicket> = {}): MyTicket => ({
    ticket_id: '11111111-1111-4111-8111-111111111111',
    ticket_code: 'AB12',
    serial_no: 7,
    status: 'CONFIRMED',
    passenger_name: 'Test Student',
    passenger_relation: 'SELF',
    is_self: true,
    route_name: 'Campus Express',
    direction: 'OUTBOUND',
    relevant_location: 'City Center',
    pickup_location: 'GIKI Gate',
    dropoff_location: 'City Center',
    departure_time: new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString(),
    bus_type: 'STUDENT',
    price: 150,
    is_cancellable: true,
    ...overrides,
});

const ticketsA = [
    makeTicket({ route_name: 'Route A Upcoming' }),
    makeTicket({
        ticket_id: '22222222-2222-4222-8222-222222222222',
        route_name: 'Route A Cancelled',
        status: 'CANCELLED_BY_ADMIN',
        is_cancellable: false,
    }),
];
const ticketsB = [
    makeTicket({ ticket_id: '33333333-3333-4333-8333-333333333333', route_name: 'Route B Upcoming' }),
];

const quota: QuotaResponse = {
    outbound: { limit: 2, used: 1, remaining: 1 },
    inbound: { limit: 2, used: 0, remaining: 2 },
};

const deferred = <T,>() => {
    let resolve!: (value: T) => void;
    let reject!: (reason: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
        resolve = res;
        reject = rej;
    });
    return { promise, resolve, reject };
};

const signInAs = async (name: 'A' | 'B') => {
    vi.mocked(authApi.signIn).mockResolvedValueOnce({
        id: `student-${name}`,
        name: `Student ${name}`,
        email: `${name.toLowerCase()}@example.test`,
        user_type: 'STUDENT',
        auth: { access_token: `test-token-${name}`, expires_at: 0 },
    });
    await useAuthStore.getState().login({ email: '', password: '', turnstile_token: '' });
    expect(useAuthStore.getState().user?.id).toBe(`student-${name}`);
};

const signOut = () => useAuthStore.getState().signOut();
const transport = () => useTransportStore.getState();

const loadTicketsAsA = async () => {
    await signInAs('A');
    vi.mocked(transportApi.getUserTickets).mockResolvedValueOnce(ticketsA);
    await transport().fetchUserTickets();
    expect(transport().myTickets).toEqual(ticketsA);
};

describe('transport store session isolation', () => {
    beforeEach(() => {
        vi.resetAllMocks();
        vi.mocked(authApi.signOut).mockResolvedValue(undefined);
        vi.spyOn(console, 'error').mockImplementation(() => {});
        // Reset both stores directly, so setup does not rely on the sign-out behaviour under test
        localStorage.clear();
        useAuthStore.setState(useAuthStore.getInitialState(), true);
        useTransportStore.setState(useTransportStore.getInitialState(), true);
    });

    afterEach(() => {
        cleanup();
        vi.restoreAllMocks();
        localStorage.clear();
    });

    it('clears all account data on sign-out', async () => {
        await loadTicketsAsA();
        useTransportStore.setState({
            quota,
            activeHolds: [{ id: 'hold-a' } as ActiveHold],
            passengers: { 'hold-a': { name: 'Student A', relation: 'SELF' } },
            isRoundTrip: true,
            initialized: true,
        });

        signOut();

        expect(transport()).toMatchObject({
            myTickets: [],
            quota: null,
            activeHolds: [],
            passengers: {},
            isRoundTrip: false,
            initialized: false,
        });
    });

    it('clears cached tickets when the account changes without a sign-out', async () => {
        await loadTicketsAsA();
        await signInAs('B');
        expect(transport().myTickets).toEqual([]);
    });

    it("never shows student A's tickets to student B while loading or after a failed refresh", async () => {
        await loadTicketsAsA();
        signOut();
        await signInAs('B');

        const pending = deferred<MyTicket[]>();
        vi.mocked(transportApi.getUserTickets).mockReturnValueOnce(pending.promise);
        render(<TicketsPage />);

        expect(screen.queryByText(/Route A/)).not.toBeInTheDocument();
        expect(screen.queryByRole('heading', { name: 'Cancelled Tickets' })).not.toBeInTheDocument();

        await act(async () => pending.reject(new Error('network down')));

        expect(transportApi.getUserTickets).toHaveBeenCalledTimes(2);
        expect(screen.queryByText(/Route A/)).not.toBeInTheDocument();
        expect(screen.queryByRole('heading', { name: 'Cancelled Tickets' })).not.toBeInTheDocument();
    });

    it("ignores student A's late ticket response after student B has loaded", async () => {
        await signInAs('A');
        const lateA = deferred<MyTicket[]>();
        vi.mocked(transportApi.getUserTickets).mockReturnValueOnce(lateA.promise);
        const fetchA = transport().fetchUserTickets();

        signOut();
        await signInAs('B');
        vi.mocked(transportApi.getUserTickets).mockResolvedValueOnce(ticketsB);
        await transport().fetchUserTickets();

        lateA.resolve(ticketsA);
        await fetchA;

        expect(transport().myTickets).toEqual(ticketsB);
    });

    it("ignores student A's late quota and holds without ending student B's loading state", async () => {
        await signInAs('A');
        const lateQuota = deferred<QuotaResponse>();
        vi.mocked(transportApi.getWeeklySummary).mockResolvedValue([]);
        vi.mocked(transportApi.getActiveHolds).mockResolvedValue([{ id: 'hold-a' } as ActiveHold]);
        vi.mocked(transportApi.getQuota).mockReturnValueOnce(lateQuota.promise);
        const fetchA = transport().fetchData();

        signOut();
        await signInAs('B');
        const pendingB = deferred<QuotaResponse>();
        vi.mocked(transportApi.getActiveHolds).mockResolvedValue([]);
        vi.mocked(transportApi.getQuota).mockReturnValueOnce(pendingB.promise);
        const fetchB = transport().fetchData();

        lateQuota.resolve(quota);
        await fetchA;
        expect(transport()).toMatchObject({ quota: null, activeHolds: [], loading: true });

        pendingB.resolve(quota);
        await fetchB;
        expect(transport()).toMatchObject({ quota, activeHolds: [], loading: false, initialized: true });
    });

    it("does not refetch for student B when student A's cancellation finishes late", async () => {
        await signInAs('A');
        const lateCancel = deferred<void>();
        vi.mocked(transportApi.cancelTicket).mockReturnValueOnce(lateCancel.promise);
        const cancelA = transport().cancelTicket('ticket-a');

        signOut();
        await signInAs('B');
        lateCancel.resolve();
        await cancelA;

        expect(transportApi.getUserTickets).not.toHaveBeenCalled();
        expect(transportApi.getQuota).not.toHaveBeenCalled();
    });

    it('fetches and shows tickets for the signed-in student', async () => {
        await signInAs('B');
        vi.mocked(transportApi.getUserTickets).mockResolvedValueOnce(ticketsB);

        render(<TicketsPage />);

        expect(await screen.findByText('Route B Upcoming')).toBeInTheDocument();
    });

    it('keeps the same student\'s tickets when a refresh fails', async () => {
        await loadTicketsAsA();
        vi.mocked(transportApi.getUserTickets).mockRejectedValueOnce(new Error('network down'));

        await transport().fetchUserTickets();

        expect(transport().myTickets).toEqual(ticketsA);
    });

    it('keeps data and accepts in-flight tickets across a silent token refresh', async () => {
        await loadTicketsAsA();
        const inFlight = deferred<MyTicket[]>();
        vi.mocked(transportApi.getUserTickets).mockReturnValueOnce(inFlight.promise);
        const fetching = transport().fetchUserTickets();

        vi.mocked(authApi.refreshToken).mockResolvedValueOnce({
            auth: { access_token: 'test-token-A-refreshed', expires_at: 0 },
        });
        await useAuthStore.getState().refreshSession();
        expect(useAuthStore.getState().token).toBe('test-token-A-refreshed');
        expect(transport().myTickets).toEqual(ticketsA);

        const updated = [ticketsA[0]];
        inFlight.resolve(updated);
        await fetching;
        expect(transport().myTickets).toEqual(updated);
    });
});
