import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { useTransportStore } from '@/client/modules/transport/store';
import type { MyTicket } from '../validators';

const getUserTickets = vi.fn();

vi.mock('../api', async (importOriginal) => {
    const actual = await importOriginal<typeof import('../api')>();
    return {
        ...actual,
        getUserTickets: (...args: unknown[]) => getUserTickets(...args),
    };
});

const STALE_TICKET = {
    ticket_id: 'stale-ticket',
    route_name: 'Campus Loop',
    departure_time: new Date(Date.now() + 86_400_000).toISOString(),
    status: 'CONFIRMED',
} as unknown as MyTicket;

beforeEach(() => {
    getUserTickets.mockReset();
    useTransportStore.setState({
        myTickets: [],
        ticketsLoaded: false,
        ticketsLoading: false,
        ticketsError: null,
    });
});

afterEach(() => {
    useTransportStore.getState().resetUserSessionState();
});

describe('transport store stale request guard (Issue #66)', () => {
    it('does not repopulate tickets after sign-out reset while fetchUserTickets is pending', async () => {
        let resolveTickets!: (tickets: MyTicket[]) => void;
        getUserTickets.mockImplementation(
            () =>
                new Promise((resolve) => {
                    resolveTickets = resolve;
                })
        );

        const fetchPromise = useTransportStore.getState().fetchUserTickets();

        useTransportStore.getState().resetUserSessionState();

        resolveTickets([STALE_TICKET]);
        await fetchPromise;

        expect(useTransportStore.getState().myTickets).toEqual([]);
        expect(useTransportStore.getState().ticketsLoaded).toBe(false);
    });
});