const resetCallbacks = new Map<string, () => void>();

export function registerUserScopedStoreReset(id: string, reset: () => void): void {
    resetCallbacks.set(id, reset);
}

export function resetAllSync(): void {
    for (const reset of resetCallbacks.values()) {
        reset();
    }
}