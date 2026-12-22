import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { cleanup, render, screen, within } from '@testing-library/react';
import type { MyTicket } from '../validators';
import { TicketsPage } from './TicketsPage';

const { storeMock } = vi.hoisted(() => ({
    storeMock: {
        activeHolds: [] as Array<{ id: string; route_name: string; expires_at: string }>,
        releaseAllHolds: vi.fn(),
        fetchUserTickets: vi.fn(),
        myTickets: [] as MyTicket[],
        loading: false,
        cancelTicket: vi.fn(),
    },
}));

vi.mock('../store', () => ({
    useTransportStore: () => storeMock,
}));

const hoursFromNow = (hours: number) => new Date(Date.now() + hours * 60 * 60 * 1000).toISOString();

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
    departure_time: hoursFromNow(2),
    bus_type: 'STUDENT',
    price: 150,
    is_cancellable: true,
    ...overrides,
});

const sectionByHeading = (name: string) => {
    const heading = screen.getByRole('heading', { name });
    const section = heading.closest('.space-y-3');
    if (!section) {
        throw new Error(`Section not found for heading: ${name}`);
    }
    return section as HTMLElement;
};

describe('TicketsPage cancelled ticket visibility', () => {
    beforeEach(() => {
        storeMock.activeHolds = [];
        storeMock.myTickets = [];
        storeMock.loading = false;
        storeMock.fetchUserTickets.mockReset();
        storeMock.releaseAllHolds.mockReset();
        storeMock.cancelTicket.mockReset();
    });

    afterEach(() => {
        cleanup();
    });

    it('shows a confirmed upcoming ticket under Your Schedule', () => {
        storeMock.myTickets = [makeTicket({ route_name: 'Upcoming Route' })];

        render(<TicketsPage />);

        const schedule = sectionByHeading('Your Schedule');
        expect(within(schedule).getByText('Upcoming Route')).toBeInTheDocument();
        expect(screen.queryByRole('heading', { name: 'Cancelled Tickets' })).not.toBeInTheDocument();
        expect(screen.queryByText('No upcoming trips.')).not.toBeInTheDocument();
    });

    it('hides a confirmed ticket outside the existing 3-hour window', () => {
        storeMock.myTickets = [
            makeTicket({
                ticket_id: '22222222-2222-4222-8222-222222222222',
                route_name: 'Expired Route',
                departure_time: hoursFromNow(-4),
            }),
        ];

        render(<TicketsPage />);

        const schedule = sectionByHeading('Your Schedule');
        expect(within(schedule).queryByText('Expired Route')).not.toBeInTheDocument();
        expect(screen.getByText('No upcoming trips.')).toBeInTheDocument();
        expect(screen.queryByRole('heading', { name: 'Cancelled Tickets' })).not.toBeInTheDocument();
    });

    it('excludes a CANCELLED ticket from Your Schedule and shows it under Cancelled Tickets', () => {
        storeMock.myTickets = [
            makeTicket({
                ticket_id: '33333333-3333-4333-8333-333333333333',
                route_name: 'User Cancelled Route',
                status: 'CANCELLED',
                is_cancellable: false,
            }),
        ];

        render(<TicketsPage />);

        const schedule = sectionByHeading('Your Schedule');
        expect(within(schedule).queryByText('User Cancelled Route')).not.toBeInTheDocument();
        expect(screen.getByText('No upcoming trips.')).toBeInTheDocument();

        const cancelled = sectionByHeading('Cancelled Tickets');
        expect(within(cancelled).getByText('User Cancelled Route')).toBeInTheDocument();
        expect(within(cancelled).getByText('CANCELLED')).toBeInTheDocument();
    });

    it('excludes a CANCELLED_BY_ADMIN ticket from Your Schedule and shows it under Cancelled Tickets', () => {
        storeMock.myTickets = [
            makeTicket({
                ticket_id: '44444444-4444-4444-8444-444444444444',
                route_name: 'Admin Cancelled Route',
                status: 'CANCELLED_BY_ADMIN',
                is_cancellable: false,
            }),
        ];

        render(<TicketsPage />);

        const schedule = sectionByHeading('Your Schedule');
        expect(within(schedule).queryByText('Admin Cancelled Route')).not.toBeInTheDocument();
        expect(screen.getByText('No upcoming trips.')).toBeInTheDocument();

        const cancelled = sectionByHeading('Cancelled Tickets');
        expect(within(cancelled).getByText('Admin Cancelled Route')).toBeInTheDocument();
        expect(within(cancelled).getByText('Cancelled by the transport office')).toBeInTheDocument();
    });

    it('keeps confirmed upcoming tickets in Your Schedule when cancelled tickets are also present', () => {
        storeMock.myTickets = [
            makeTicket({
                ticket_id: '55555555-5555-4555-8555-555555555555',
                route_name: 'Still Upcoming',
            }),
            makeTicket({
                ticket_id: '66666666-6666-4666-8666-666666666666',
                route_name: 'Office Cancelled',
                status: 'CANCELLED_BY_ADMIN',
                is_cancellable: false,
            }),
        ];

        render(<TicketsPage />);

        expect(within(sectionByHeading('Your Schedule')).getByText('Still Upcoming')).toBeInTheDocument();
        expect(within(sectionByHeading('Your Schedule')).queryByText('Office Cancelled')).not.toBeInTheDocument();
        expect(within(sectionByHeading('Cancelled Tickets')).getByText('Office Cancelled')).toBeInTheDocument();
        expect(within(sectionByHeading('Cancelled Tickets')).queryByText('Still Upcoming')).not.toBeInTheDocument();
    });

    it('sorts cancelled tickets by departure time ascending', () => {
        storeMock.myTickets = [
            makeTicket({
                ticket_id: '77777777-7777-4777-8777-777777777777',
                ticket_code: 'CD34',
                serial_no: 12,
                route_name: 'Later Cancelled Route',
                status: 'CANCELLED_BY_ADMIN',
                is_cancellable: false,
                departure_time: hoursFromNow(5),
            }),
            makeTicket({
                ticket_id: '88888888-8888-4888-8888-888888888888',
                ticket_code: 'EF56',
                serial_no: 3,
                route_name: 'Earlier Cancelled Route',
                status: 'CANCELLED',
                is_cancellable: false,
                departure_time: hoursFromNow(1),
            }),
        ];

        render(<TicketsPage />);

        const cancelled = sectionByHeading('Cancelled Tickets');
        const earlier = within(cancelled).getByText('Earlier Cancelled Route');
        const later = within(cancelled).getByText('Later Cancelled Route');
        expect(earlier.compareDocumentPosition(later) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    });

    it('keeps cancelled tickets visible while upcoming-ticket skeletons are shown', () => {
        storeMock.loading = true;
        storeMock.myTickets = [
            makeTicket({
                ticket_id: '99999999-9999-4999-8999-999999999999',
                ticket_code: 'GH78',
                serial_no: 9,
                route_name: 'Visible Cancelled Route',
                status: 'CANCELLED_BY_ADMIN',
                is_cancellable: false,
            }),
        ];

        render(<TicketsPage />);

        const schedule = sectionByHeading('Your Schedule');
        expect(screen.getByText('Syncing...')).toBeInTheDocument();
        expect(schedule.querySelectorAll('.animate-pulse').length).toBeGreaterThan(0);
        expect(within(schedule).queryByText('Visible Cancelled Route')).not.toBeInTheDocument();
        expect(screen.queryByText('No upcoming trips.')).not.toBeInTheDocument();

        const cancelled = sectionByHeading('Cancelled Tickets');
        expect(within(cancelled).getByText('Visible Cancelled Route')).toBeInTheDocument();
        expect(within(cancelled).getByText('Cancelled by the transport office')).toBeInTheDocument();
    });
});
