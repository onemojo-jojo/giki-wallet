import { describe, expect, it } from 'vitest';
import {
    batchManualStatusTargetIds,
    isAllSelectableTripsSelected,
    isBatchSelectableTrip,
    pruneSelectedTripIds,
    selectableTripIds,
    toggleSelectAllIds,
} from './batchSelection';

const trips = [
    { id: 'open-1', status: 'OPEN' },
    { id: 'closed-1', status: 'CLOSED' },
    { id: 'cancelled-1', status: 'CANCELLED' },
];

describe('batch trip selection', () => {
    it('excludes cancelled trips from selectable ids', () => {
        expect(selectableTripIds(trips)).toEqual(['open-1', 'closed-1']);
    });

    it('select-all excludes cancelled trips', () => {
        const selected = toggleSelectAllIds(trips, new Set());
        expect(Array.from(selected)).toEqual(['open-1', 'closed-1']);
    });

    it('reports all selectable trips selected only when non-cancelled rows are selected', () => {
        const partial = new Set(['open-1']);
        expect(isAllSelectableTripsSelected(trips, partial)).toBe(false);

        const allSelectable = new Set(['open-1', 'closed-1']);
        expect(isAllSelectableTripsSelected(trips, allSelectable)).toBe(true);

        const includesCancelled = new Set(['open-1', 'closed-1', 'cancelled-1']);
        expect(isAllSelectableTripsSelected(trips, includesCancelled)).toBe(true);
    });

    it('batch force open excludes cancelled trips', () => {
        const selected = new Set(['open-1', 'cancelled-1']);
        expect(batchManualStatusTargetIds(selected, trips)).toEqual(['open-1']);
    });

    it('batch force close excludes cancelled trips', () => {
        const selected = new Set(['closed-1', 'cancelled-1']);
        expect(batchManualStatusTargetIds(selected, trips)).toEqual(['closed-1']);
    });

    it('prunes cancelled and out-of-filter trips from selection', () => {
        const filtered = [{ id: 'open-1', status: 'OPEN' }];
        const pruned = pruneSelectedTripIds(new Set(['open-1', 'cancelled-1', 'closed-1']), filtered);
        expect(Array.from(pruned)).toEqual(['open-1']);
    });

    it('per-row batch selectability matches cancelled status', () => {
        expect(isBatchSelectableTrip({ status: 'CANCELLED' })).toBe(false);
        expect(isBatchSelectableTrip({ status: 'OPEN' })).toBe(true);
    });
});