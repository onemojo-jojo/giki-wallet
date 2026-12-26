export function setWebLocks(locks: unknown) {
    Object.defineProperty(navigator, 'locks', { configurable: true, value: locks });
}

/** Exclusive, non-reentrant locks with the same queueing behaviour as navigator.locks.request. */
export function createWebLocks() {
    const tails = new Map<string, Promise<unknown>>();
    return {
        request<T>(name: string, callback: () => Promise<T>): Promise<T> {
            const run = (tails.get(name) ?? Promise.resolve()).then(callback);
            tails.set(name, run.catch(() => {}));
            return run;
        },
    };
}
