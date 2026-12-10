export type TripBatchSelectable = { id: string; status: string };

export function isBatchSelectableTrip(trip: { status: string }): boolean {
    return trip.status !== 'CANCELLED';
}

export function selectableTrips<T extends TripBatchSelectable>(trips: T[]): T[] {
    return trips.filter(isBatchSelectableTrip);
}

export function selectableTripIds<T extends TripBatchSelectable>(trips: T[]): string[] {
    return selectableTrips(trips).map((trip) => trip.id);
}

export function isAllSelectableTripsSelected<T extends TripBatchSelectable>(
    trips: T[],
    selectedIds: ReadonlySet<string>,
): boolean {
    const selectable = selectableTrips(trips);
    return selectable.length > 0 && selectable.every((trip) => selectedIds.has(trip.id));
}

export function toggleSelectAllIds<T extends TripBatchSelectable>(
    trips: T[],
    selectedIds: ReadonlySet<string>,
): Set<string> {
    const selectable = selectableTrips(trips);
    if (selectable.length === 0) {
        return new Set();
    }
    if (isAllSelectableTripsSelected(trips, selectedIds)) {
        return new Set();
    }
    return new Set(selectable.map((trip) => trip.id));
}

export function batchManualStatusTargetIds(
    selectedIds: ReadonlySet<string>,
    trips: TripBatchSelectable[],
): string[] {
    const selectableIds = new Set(selectableTripIds(trips));
    return Array.from(selectedIds).filter((id) => selectableIds.has(id));
}

export function pruneSelectedTripIds(
    selectedIds: ReadonlySet<string>,
    trips: TripBatchSelectable[],
): Set<string> {
    const allowed = new Set(selectableTripIds(trips));
    const next = new Set<string>();
    for (const id of selectedIds) {
        if (allowed.has(id)) {
            next.add(id);
        }
    }
    return next;
}