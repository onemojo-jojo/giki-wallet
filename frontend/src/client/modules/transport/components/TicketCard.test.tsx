import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { cleanup, render, screen } from '@testing-library/react';
import type { MyTicket } from '../validators';
import { TicketCard } from './TicketCard';

const { storeMock } = vi.hoisted(() => ({
    storeMock: {
        cancelTicket: vi.fn(),
    },
}));

vi.mock('../store', () => ({
    useTransportStore: () => storeMock,
}));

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
    departure_time: '2099-01-01T10:00:00.000Z',
    bus_type: 'STUDENT',
    price: 150,
    is_cancellable: true,
    ...overrides,
});

describe('TicketCard cancellation labels', () => {
    beforeEach(() => {
        storeMock.cancelTicket.mockReset();
    });

    afterEach(() => {
        cleanup();
    });

    it('displays Cancelled by the transport office for admin cancellation', () => {
        render(
            <TicketCard
                ticket={makeTicket({
                    status: 'CANCELLED_BY_ADMIN',
                    is_cancellable: false,
                })}
            />
        );

        expect(screen.getByText('Cancelled by the transport office')).toBeInTheDocument();
        expect(screen.queryByText('CANCELLED_BY_ADMIN')).not.toBeInTheDocument();
    });

    it('retains the CANCELLED label for an ordinary cancellation', () => {
        render(
            <TicketCard
                ticket={makeTicket({
                    status: 'CANCELLED',
                    is_cancellable: false,
                })}
            />
        );

        expect(screen.getByText('CANCELLED')).toBeInTheDocument();
        expect(screen.queryByText('Cancelled by the transport office')).not.toBeInTheDocument();
    });

    it('does not expose the cancellation action on cancelled tickets', () => {
        const { rerender } = render(
            <TicketCard
                ticket={makeTicket({
                    status: 'CANCELLED',
                    is_cancellable: false,
                })}
            />
        );

        expect(screen.getByText('Campus Express')).toBeInTheDocument();
        expect(screen.getByText('CANCELLED')).toBeInTheDocument();
        expect(screen.queryByRole('button', { name: 'Cancel Ticket' })).not.toBeInTheDocument();

        rerender(
            <TicketCard
                ticket={makeTicket({
                    status: 'CANCELLED_BY_ADMIN',
                    is_cancellable: true,
                })}
            />
        );

        expect(screen.getByText('Campus Express')).toBeInTheDocument();
        expect(screen.getByText('Cancelled by the transport office')).toBeInTheDocument();
        expect(screen.queryByRole('button', { name: 'Cancel Ticket' })).not.toBeInTheDocument();
    });

    it('does not display a completed-refund claim on cancelled tickets', () => {
        const { rerender } = render(
            <TicketCard
                ticket={makeTicket({
                    status: 'CANCELLED',
                    is_cancellable: false,
                })}
            />
        );

        expect(screen.getByText('Campus Express')).toBeInTheDocument();
        expect(screen.getByText('CANCELLED')).toBeInTheDocument();
        expect(screen.queryByText(/refund/i)).not.toBeInTheDocument();

        rerender(
            <TicketCard
                ticket={makeTicket({
                    status: 'CANCELLED_BY_ADMIN',
                    is_cancellable: false,
                })}
            />
        );

        expect(screen.getByText('Campus Express')).toBeInTheDocument();
        expect(screen.getByText('Cancelled by the transport office')).toBeInTheDocument();
        expect(screen.queryByText(/refund/i)).not.toBeInTheDocument();
        expect(screen.queryByText(/refunded/i)).not.toBeInTheDocument();
        expect(screen.queryByText(/refund has been completed/i)).not.toBeInTheDocument();
    });
});
