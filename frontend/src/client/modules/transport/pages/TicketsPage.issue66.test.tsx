import { act } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { TicketsPage } from './TicketsPage';

const mockFetchUserTickets = vi.fn();

vi.mock('../store', () => ({
    useTransportStore: () => ({
        activeHolds: [],
        releaseAllHolds: vi.fn(),
        fetchUserTickets: mockFetchUserTickets,
        myTickets: [],
        ticketsLoading: false,
        ticketsError: 'Could not load your tickets. Please try again.',
        ticketsLoaded: true,
    }),
}));

vi.mock('../components/TicketCard', () => ({
    TicketCard: () => null,
}));

vi.mock('../components/TicketCardSkeleton', () => ({
    TicketCardSkeleton: () => null,
}));

describe('TicketsPage ticket fetch UX (Issue #66)', () => {
    let container: HTMLDivElement;
    let root: Root;

    beforeEach(() => {
        mockFetchUserTickets.mockReset();
        container = document.createElement('div');
        document.body.appendChild(container);
        root = createRoot(container);
    });

    afterEach(() => {
        act(() => {
            root.unmount();
        });
        container.remove();
    });

    it('shows an error and retry action instead of the empty state when ticket fetch fails', () => {
        act(() => {
            root.render(<TicketsPage />);
        });

        const text = container.textContent ?? '';
        expect(text).toContain('Could not load your tickets. Please try again.');
        expect(text).toContain('Retry');
        expect(text).not.toContain('No upcoming trips.');
    });
});