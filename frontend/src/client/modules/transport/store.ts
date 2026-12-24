import { create } from 'zustand';
import { useAuthStore } from '@/shared/stores/authStore';
import {
    getWeeklySummary,
    getQuota,
    getActiveHolds,
    releaseAllActiveHolds,
    holdSeats,
    confirmBatch,
    getUserTickets,
    cancelTicket,
} from './api';
import type {
    Trip,
    QuotaResponse,
    ActiveHold,
    HoldSeatsResponse,
    BookingSelection,
    BookingDraft,
    Passenger,
    MyTicket,
} from './validators';
import { bookingSelectionSchema } from './validators';
import { getGIKIStopObject } from './utils';
import { getErrorMessage, logError, AppError } from '@/lib/errors';
import { registerUserScopedStoreReset } from '@/shared/session/userScopedStoreRegistry';
import { toast } from 'sonner';

// ============================================================================
// STATE INTERFACE
// ============================================================================

interface TransportState {
    // Data
    allTrips: Trip[];
    quota: QuotaResponse | null;
    activeHolds: ActiveHold[];
    myTickets: MyTicket[];
    ticketsLoading: boolean;
    ticketsError: string | null;
    ticketsLoaded: boolean;
    loading: boolean;
    initialized: boolean;
    error: string | null;

    // Booking Flow
    direction: 'OUTBOUND' | 'INBOUND';
    isRoundTrip: boolean; // Feature 2: Round Trip Toggle
    outboundSelection: BookingSelection | null;
    returnSelection: BookingSelection | null;
    passengers: Record<string, Passenger>;

    // Senior UX: Drafts for form re-hydration
    draftOutbound: BookingDraft;
    draftInbound: BookingDraft;

    // Actions
    fetchData: (showLoading?: boolean) => Promise<void>;
    /** Resolves to whether the seats were released, even if the refresh that follows fails. */
    releaseAllHolds: () => Promise<boolean>;
    setDirection: (d: 'OUTBOUND' | 'INBOUND') => void;
    setRoundTrip: (enabled: boolean) => void;
    updatePassenger: (holdId: string, passenger: Passenger) => void;
    resetBookingFlow: () => void;
    addSelection: (selection: BookingSelection, turnstileToken: string) => Promise<void>;
    updateDraft: (direction: 'OUTBOUND' | 'INBOUND', draft: Partial<BookingDraft>) => void;
    confirmBooking: (confirmations: Array<{ holdId: string; passengerName: string; passengerRelation: string }>, turnstileToken: string) => Promise<void>;
    fetchUserTickets: () => Promise<void>;
    cancelTicket: (ticketId: string) => Promise<void>;
    canProceed: () => boolean;
    resetUserSessionState: () => void;
}

// ============================================================================
// STORE IMPLEMENTATION
// ============================================================================

let transportSessionGeneration = 0;

export const useTransportStore = create<TransportState>((set, get) => ({
    // Initial State
    allTrips: [],
    quota: null,
    activeHolds: [],
    myTickets: [],
    ticketsLoading: false,
    ticketsError: null,
    ticketsLoaded: false,
    loading: false,
    initialized: false,
    error: null,
    direction: 'OUTBOUND', // Default to Outbound (from GIKI)
    isRoundTrip: false,
    outboundSelection: null,
    returnSelection: null,
    passengers: {},
    draftOutbound: { ticketCount: 1 },
    draftInbound: { ticketCount: 1 },

    // ========================================================================
    // ACTIONS
    // ========================================================================

    setRoundTrip: (enabled) => {
        const { activeHolds, releaseAllHolds } = get();
        if (enabled && activeHolds.length > 0) {
            toast.error('Please release active reservations before enabling Round Trip mode');
            return;
        }

        // Feature: If turning OFF, reset to OUTBOUND to avoid being "stuck" in a hidden return leg
        if (!enabled) {
            set({ direction: 'OUTBOUND' });
        }

        set({ isRoundTrip: enabled });
    },

    setDirection: (direction) => {
        set({ direction });
    },

    updatePassenger: (holdId: string, passenger: Passenger) => set((state: TransportState) => ({
        passengers: { ...state.passengers, [holdId]: passenger }
    })),

    resetBookingFlow: () => {
        set({
            outboundSelection: null,
            returnSelection: null,
            passengers: {},
            draftOutbound: { ticketCount: 1 },
            draftInbound: { ticketCount: 1 },
        });
    },

    updateDraft: (direction: 'OUTBOUND' | 'INBOUND', draft: Partial<BookingDraft>) => {
        if (direction === 'OUTBOUND') {
            set((state: TransportState) => ({ draftOutbound: { ...state.draftOutbound, ...draft } }));
        } else {
            set((state: TransportState) => ({ draftInbound: { ...state.draftInbound, ...draft } }));
        }
    },

    // ========================================================================
    // DATA FETCHING
    // ========================================================================

    fetchData: async (showLoading = true) => {
        const generation = transportSessionGeneration;
        if (showLoading) set({ loading: true });
        try {
            const [tripsData, quotaData, holdsData] = await Promise.all([
                getWeeklySummary(),
                getQuota(),
                getActiveHolds()
            ]);

            if (generation !== transportSessionGeneration) {
                return;
            }

            const user = useAuthStore.getState().user;
            const role = user?.user_type.toUpperCase();

            const filteredTrips = (tripsData || []).filter(trip => {
                // Filtering Logic (Case-Insensitive):
                // 1. Admins see everything.
                // 2. Students see ONLY 'STUDENT' buses.
                // 3. Employees see ONLY 'EMPLOYEE' buses.
                const busType = trip.bus_type.toUpperCase();
                if (role === 'STUDENT' && busType !== 'STUDENT') return false;
                if (role === 'EMPLOYEE' && busType !== 'EMPLOYEE') return false;

                return true;
            });

            set({
                allTrips: filteredTrips,
                quota: quotaData,
                activeHolds: holdsData,
                initialized: true,
                error: null
            });
        } catch (e) {
            if (generation !== transportSessionGeneration) {
                return;
            }
            const msg = getErrorMessage(e);
            set({ error: msg });
            toast.error(msg);
            if (e instanceof AppError) {
                logError(e, { action: 'fetchData' });
            }
        } finally {
            if (showLoading && generation === transportSessionGeneration) {
                set({ loading: false });
            }
        }
    },

    fetchUserTickets: async () => {
        const generation = transportSessionGeneration;
        set({ ticketsLoading: true, ticketsError: null });
        try {
            const tickets = await getUserTickets();
            if (generation !== transportSessionGeneration) {
                return;
            }
            set({
                myTickets: tickets,
                ticketsLoading: false,
                ticketsError: null,
                ticketsLoaded: true,
            });
        } catch (e) {
            if (generation !== transportSessionGeneration) {
                return;
            }
            const msg = getErrorMessage(e);
            console.error('Failed to fetch tickets', e);
            set({
                ticketsLoading: false,
                ticketsError: msg,
            });
        }
    },

    releaseAllHolds: async () => {
        const generation = transportSessionGeneration;
        set({ loading: true });
        try {
            await releaseAllActiveHolds();
            // If the session changed meanwhile, the seats are released but the state is another user's.
            if (generation !== transportSessionGeneration) {
                return true;
            }
            await get().fetchData(false);
            if (generation !== transportSessionGeneration) {
                return true;
            }
            // A failed refresh keeps the old holds, but those seats are already released.
            if (get().error !== null) set({ activeHolds: [] });
            get().resetBookingFlow();
            toast.success('Reservations released');
            return true;
        } catch (e) {
            if (generation !== transportSessionGeneration) {
                return false;
            }
            const msg = getErrorMessage(e);
            toast.error(msg);
            if (e instanceof AppError) {
                logError(e, { action: 'releaseAllHolds' });
            }
            return false;
        } finally {
            if (generation === transportSessionGeneration) {
                set({ loading: false });
            }
        }
    },

    // ========================================================================
    // BOOKING FLOW
    // ========================================================================

    addSelection: async (selection: BookingSelection, turnstileToken: string) => {
        const parseResult = bookingSelectionSchema.safeParse(selection);
        if (!parseResult.success) {
            toast.error('Invalid booking selection');
            return;
        }

        // Infer direction from the booking selection BEFORE try block
        // OUTBOUND: pickup from GIKI, INBOUND: dropoff at GIKI
        const trip = get().allTrips.find(t => t.id === selection.tripId);
        if (!trip) {
            toast.error('Trip not found');
            return;
        }
        const gikiStop = getGIKIStopObject(trip.stops || []);
        const direction: 'OUTBOUND' | 'INBOUND' = gikiStop && selection.pickupId === gikiStop.stop_id 
            ? 'OUTBOUND' 
            : 'INBOUND';

        const generation = transportSessionGeneration;
        set({ loading: true });
        try {

            // Validate pickup/dropoff based on inferred direction
            if (direction === 'OUTBOUND' && gikiStop && selection.pickupId !== gikiStop.stop_id) {
                toast.error('Outbound trips must pick up from GIKI');
                if (generation === transportSessionGeneration) {
                    set({ loading: false });
                }
                return;
            }

            if (direction === 'INBOUND' && gikiStop && selection.dropoffId !== gikiStop.stop_id) {
                toast.error('Inbound trips must drop off at GIKI');
                if (generation === transportSessionGeneration) {
                    set({ loading: false });
                }
                return;
            }

            const resp = await holdSeats({
                trip_id: selection.tripId,
                count: selection.ticketCount,
                pickup_stop_id: selection.pickupId,
                dropoff_stop_id: selection.dropoffId,
                turnstile_token: turnstileToken,
            });

            if (generation !== transportSessionGeneration) {
                return;
            }

            await get().fetchData(false);

            if (generation !== transportSessionGeneration) {
                return;
            }

            const user = useAuthStore.getState().user;
            const newPassengers: Record<string, Passenger> = {};
            resp.holds.forEach(h => {
                newPassengers[h.hold_id] = {
                    name: '',
                    relation: 'GUEST' as const
                };
            });

            if (resp.holds.length > 0) {
                const currentData = get();
                const currentTripHolds = currentData.activeHolds.filter(h => h.trip_id === selection.tripId);
                const existingSelfOnTrip = currentTripHolds.some(h =>
                    currentData.passengers[h.id]?.relation === 'SELF'
                );

                if (!existingSelfOnTrip) {
                    newPassengers[resp.holds[0].hold_id] = {
                        name: user?.name || '',
                        relation: 'SELF'
                    };
                }
            }

            const { isRoundTrip } = get();

            if (generation !== transportSessionGeneration) {
                return;
            }

            if (direction === 'OUTBOUND') {
                const alreadySelectedReturn = !!get().returnSelection;
                set(state => ({
                    outboundSelection: selection,
                    draftOutbound: selection, // Sync draft on success
                    passengers: { ...state.passengers, ...newPassengers },
                    direction: (isRoundTrip && !alreadySelectedReturn) ? 'INBOUND' : 'OUTBOUND'
                }));
                if (isRoundTrip && !alreadySelectedReturn) {
                    toast.success('Outbound seat held! Now select Return trip.');
                }
            } else {
                const alreadySelectedOutbound = !!get().outboundSelection;
                set(state => ({
                    returnSelection: selection,
                    draftInbound: selection, // Sync draft on success
                    passengers: { ...state.passengers, ...newPassengers },
                    direction: (isRoundTrip && !alreadySelectedOutbound) ? 'OUTBOUND' : 'INBOUND'
                }));
                if (isRoundTrip && !alreadySelectedOutbound) {
                    toast.success('Return seat held! Now select Outbound trip.');
                }
            }
        } catch (e) {
            if (generation !== transportSessionGeneration) {
                return;
            }
            const { isRoundTrip, activeHolds, releaseAllHolds } = get();

            // Use inferred direction (not store state)
            if (isRoundTrip && direction === 'INBOUND' && activeHolds.length > 0) {
                toast.error("Return trip is sold out", {
                    description: "You still have your Outbound seat held.",
                    action: {
                        label: "Release Outbound",
                        onClick: () => {
                            void releaseAllHolds();
                        }
                    },
                    cancel: {
                        label: "Keep It",
                        onClick: () => {
                            set({ isRoundTrip: false, direction: 'OUTBOUND' });
                            toast.success("Switched to One-Way trip");
                        }
                    },
                    duration: 10000,
                });
            } else {
                const msg = getErrorMessage(e);
                toast.error(msg);
            }

            if (e instanceof AppError) {
                logError(e, { action: 'addSelection', tripId: selection.tripId });
            }
        } finally {
            if (generation === transportSessionGeneration) {
                set({ loading: false });
            }
        }
    },

    confirmBooking: async (confirmations, turnstileToken) => {
        if (confirmations.length === 0) return;

        const generation = transportSessionGeneration;
        set({ loading: true });
        try {
            const apiConfirmations = confirmations.map(h => ({
                hold_id: h.holdId,
                passenger_name: h.passengerName,
                passenger_relation: h.passengerRelation as 'SELF' | 'SPOUSE' | 'CHILD' | 'PARENT' | 'GUEST'
            }));

            // OPTIMISTIC UPDATE: Calculate counts to update quota locally
            const { activeHolds, quota } = get();
            const outboundCount = confirmations.filter(c =>
                activeHolds.find(h => h.id === c.holdId)?.direction === 'OUTBOUND'
            ).length;
            const inboundCount = confirmations.filter(c =>
                activeHolds.find(h => h.id === c.holdId)?.direction === 'INBOUND'
            ).length;

            await confirmBatch({ confirmations: apiConfirmations, turnstile_token: turnstileToken });

            if (generation !== transportSessionGeneration) {
                return;
            }

            if (quota) {
                set({
                    quota: {
                        outbound: {
                            ...quota.outbound,
                            used: quota.outbound.used + outboundCount,
                            remaining: Math.max(0, quota.outbound.remaining - outboundCount),
                        },
                        inbound: {
                            ...quota.inbound,
                            used: quota.inbound.used + inboundCount,
                            remaining: Math.max(0, quota.inbound.remaining - inboundCount),
                        }
                    }
                });
            }

            await get().fetchData(false);

            if (generation !== transportSessionGeneration) {
                return;
            }

            toast.success('Booking confirmed!');
            get().resetBookingFlow();
        } catch (e) {
            if (generation !== transportSessionGeneration) {
                throw e;
            }
            const msg = getErrorMessage(e);
            toast.error(msg);
            if (e instanceof AppError) {
                logError(e, { action: 'confirmBooking', count: confirmations.length });
            }
            throw e;
        } finally {
            if (generation === transportSessionGeneration) {
                set({ loading: false });
            }
        }
    },

    cancelTicket: async (ticketId: string) => {
        const generation = transportSessionGeneration;
        set({ loading: true });
        try {
            await cancelTicket(ticketId);
            if (generation !== transportSessionGeneration) {
                return;
            }
            await get().fetchUserTickets();
            if (generation !== transportSessionGeneration) {
                return;
            }
            await get().fetchData(false); // Update quota/seats if necessary
            if (generation !== transportSessionGeneration) {
                return;
            }
            toast.success('Ticket cancelled successfully');
        } catch (e) {
            if (generation !== transportSessionGeneration) {
                return;
            }
            if (e instanceof AppError) {
                if (e.statusCode === 400) {

                    if (e.code === 'CANCELLATION_CLOSED' || e.message.includes('closed')) {
                        toast.error("Too late to cancel!", {
                            description: "The bus is departing soon or booking window has closed."
                        });
                        return;
                    }
                }
                logError(e, { action: 'cancelTicket', ticketId });
            }
            const msg = getErrorMessage(e);
            toast.error(msg);
        } finally {
            if (generation === transportSessionGeneration) {
                set({ loading: false });
            }
        }
    },

    canProceed: () => {
        const { isRoundTrip, outboundSelection, returnSelection } = get();
        if (isRoundTrip) {
            return !!(outboundSelection && returnSelection);
        }
        return !!(outboundSelection || returnSelection);
    },

    resetUserSessionState: () => {
        transportSessionGeneration += 1;
        get().resetBookingFlow();
        set({
            allTrips: [],
            quota: null,
            activeHolds: [],
            myTickets: [],
            ticketsLoading: false,
            ticketsError: null,
            ticketsLoaded: false,
            loading: false,
            initialized: false,
            error: null,
            direction: 'OUTBOUND',
            isRoundTrip: false,
        });
    },
}));

registerUserScopedStoreReset('transport', () => {
    useTransportStore.getState().resetUserSessionState();
});
