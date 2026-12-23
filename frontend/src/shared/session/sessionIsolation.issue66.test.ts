import { AxiosError, type AxiosResponse, type InternalAxiosRequestConfig } from 'axios';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// Runs the real interceptor, auth store, stores and refresh code against a simulated server.
// Only the network adapter and Web Locks are fake. The server mirrors the backend: refresh
// tokens are single-use, reuse revokes the whole family, and responses write the cookie.

type Account = 'A' | 'B';
type Reply = { status: number; data: unknown; contentType?: string; cookie?: string | null };
type Gate = { arrived: Promise<void>; markArrived: () => void; opened: Promise<void>; open: () => void };

const HTML = '<!doctype html><html><body>Bad gateway</body></html>';
const HOLDS = '/transport/holds/active';
const RAW_ERROR = 'dial tcp 10.0.0.4:5432: connection refused';

function createServer() {
    const refreshTokens = new Map<string, { account: Account; revoked: boolean }>();
    const liveAccessTokens = new Set<string>();
    const gates = new Map<string, Gate>();
    let issued = 0;

    const server = {
        /** The browser's HttpOnly refresh cookie, shared by every tab. */
        cookie: null as string | null,
        holds: { A: 2, B: 2 } as Record<Account, number>,
        requests: [] as string[],
        timeouts: new Map<string, number | undefined>(),
        /** Replaces the reply for a URL. */
        override: null as ((url: string) => Reply | null) | null,

        issue(account: Account) {
            issued += 1;
            const refresh = `refresh-${account}-${issued}`;
            const access = `access-${account}-${issued}`;
            refreshTokens.set(refresh, { account, revoked: false });
            liveAccessTokens.add(access);
            return { refresh, access };
        },
        expireAccessToken: (token: string | null) => liveAccessTokens.delete(token ?? ''),
        revokeRefreshToken(token: string | null) {
            const stored = refreshTokens.get(token ?? '');
            if (stored) stored.revoked = true;
        },
        /** Holds the next response for a URL until the gate is opened. */
        gate(url: string): Gate {
            let markArrived = () => {};
            let open = () => {};
            const arrived = new Promise<void>((resolve) => (markArrived = resolve));
            const opened = new Promise<void>((resolve) => (open = resolve));
            const gate = { arrived, markArrived, opened, open };
            gates.set(url, gate);
            return gate;
        },
        count: (request: string) => server.requests.filter((r) => r === request).length,
    };

    const rejected = (code: string, cookie?: null): Reply => ({
        status: 401,
        data: { success: false, error: { code, message: 'rejected' } },
        cookie,
    });

    const signedIn = (account: Account, access: string) => ({
        success: true,
        data: { id: account, name: account, email: account, user_type: 'STUDENT', auth: { access_token: access, expires_at: 1 } },
    });

    function refresh(): Reply {
        const sent = refreshTokens.get(server.cookie ?? '');
        if (!sent) return rejected('INVALID_REFRESH_TOKEN');
        if (sent.revoked) {
            refreshTokens.forEach((token) => {
                if (token.account === sent.account) token.revoked = true;
            });
            return rejected('INVALID_REFRESH_TOKEN', null);
        }
        sent.revoked = true;
        const next = server.issue(sent.account);
        return { status: 200, data: signedIn(sent.account, next.access), cookie: next.refresh };
    }

    function handle(config: InternalAxiosRequestConfig, url: string): Reply {
        const overridden = server.override?.(url);
        if (overridden) return overridden;

        if (url === '/auth/signin') {
            const account = JSON.parse(String(config.data)).email as Account;
            const next = server.issue(account);
            return { status: 200, data: signedIn(account, next.access), cookie: next.refresh };
        }
        if (url === '/auth/verify') {
            const next = server.issue('B');
            return { status: 200, data: signedIn('B', next.access), cookie: next.refresh };
        }
        if (url === '/auth/signout') return { status: 204, data: '', cookie: null };
        if (url === '/auth/refresh') return refresh();

        const token = String(config.headers.Authorization ?? '').replace('Bearer ', '');
        if (!liveAccessTokens.has(token)) return rejected('INVALID_TOKEN');

        const account = token.split('-')[1] as Account;
        if (url === HOLDS && config.method === 'delete') server.holds[account] = 0;
        return { status: 200, data: { success: true, data: { servedAs: account } } };
    }

    async function adapter(config: InternalAxiosRequestConfig): Promise<AxiosResponse> {
        const url = config.url ?? '';
        const canceled = () => new AxiosError('canceled', 'ERR_CANCELED', config);
        if (config.signal?.aborted) throw canceled();

        server.requests.push(`${config.method} ${url}`);
        server.timeouts.set(url, config.timeout);
        const reply = handle(config, url);

        const gate = gates.get(url);
        if (gate) {
            gates.delete(url);
            gate.markArrived();
            // An aborted request never applies its Set-Cookie header.
            const aborted = new Promise<never>((_, reject) => {
                config.signal?.addEventListener?.('abort', () => reject(canceled()));
            });
            await Promise.race([gate.opened, aborted]);
        }

        if (reply.cookie !== undefined) server.cookie = reply.cookie;
        const response: AxiosResponse = {
            status: reply.status,
            statusText: '',
            data: reply.data,
            headers: { 'content-type': reply.contentType ?? 'application/json' },
            config,
        };
        if (reply.status === 0) throw new AxiosError('timeout', AxiosError.ECONNABORTED, config);
        if (reply.status >= 400) {
            throw new AxiosError(RAW_ERROR, AxiosError.ERR_BAD_RESPONSE, config, undefined, response);
        }
        return response;
    }

    return { ...server, server, adapter };
}

type SimulatedServer = ReturnType<typeof createServer>['server'];
let server: SimulatedServer;
let adapter: ReturnType<typeof createServer>['adapter'];

/** Loads a fresh copy of the app's modules, as a separate browser tab would. */
async function openTab() {
    vi.resetModules();
    const { apiClient } = await import('@/lib/axios');
    const { useAuthStore } = await import('@/shared/stores/authStore');
    const { useTransportStore } = await import('@/client/modules/transport/store');
    apiClient.defaults.adapter = adapter;

    return {
        api: apiClient,
        auth: useAuthStore,
        transport: useTransportStore,
        signIn: (account: Account) =>
            useAuthStore.getState().login({ email: account, password: 'x', turnstile_token: 'x' }),
        signOut: () => useAuthStore.getState().signOut(),
        expireToken: () => server.expireAccessToken(useAuthStore.getState().token),
    };
}

type Tab = Awaited<ReturnType<typeof openTab>>;

async function tabSignedInAsA(): Promise<Tab> {
    const tab = await openTab();
    await tab.signIn('A');
    return tab;
}

const servedAs = (response: AxiosResponse) => (response.data as { servedAs: Account }).servedAs;
const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

function setWebLocks(locks: unknown) {
    Object.defineProperty(navigator, 'locks', { configurable: true, value: locks });
}

/** Exclusive lock with the same queueing behaviour as navigator.locks.request. */
function createWebLocks() {
    let tail: Promise<unknown> = Promise.resolve();
    return {
        request<T>(_name: string, callback: () => Promise<T>): Promise<T> {
            const run = tail.then(callback);
            tail = run.catch(() => {});
            return run;
        },
    };
}

beforeEach(() => {
    localStorage.clear();
    ({ server, adapter } = createServer());
    setWebLocks(undefined);
    vi.spyOn(console, 'error').mockImplementation(() => {});
    vi.spyOn(console, 'warn').mockImplementation(() => {});
});

afterEach(() => {
    Reflect.deleteProperty(navigator, 'locks');
    vi.restoreAllMocks();
    localStorage.clear();
});

describe('late 401 from a previous session', () => {
    it("does not replay A's request with B's credentials", async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const lateResponse = server.gate(HOLDS);
        const request = tab.api.delete(HOLDS);
        const outcome = expect(request).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await lateResponse.arrived;

        tab.signOut();
        await tab.signIn('B');
        lateResponse.open();
        await outcome;

        expect(server.count(`delete ${HOLDS}`)).toBe(1);
        expect(server.count('post /auth/refresh')).toBe(0);
        expect(server.holds.B).toBe(2);
        expect(tab.auth.getState().user?.id).toBe('B');
    });

    it("does not join B's refresh and replay as B", async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const lateResponse = server.gate(HOLDS);
        const fromA = tab.api.delete(HOLDS);
        const outcome = expect(fromA).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await lateResponse.arrived;

        tab.signOut();
        await tab.signIn('B');
        tab.expireToken();
        const refreshOfB = server.gate('/auth/refresh');
        const fromB = tab.api.get('/wallet');
        await refreshOfB.arrived;
        lateResponse.open();
        await outcome;
        refreshOfB.open();

        expect(servedAs(await fromB)).toBe('B');
        expect(server.holds.B).toBe(2);
    });

    it('does not sign A back in after sign-out', async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const lateResponse = server.gate('/wallet');
        const outcome = expect(tab.api.get('/wallet')).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await lateResponse.arrived;

        const pendingSignOut = server.gate('/auth/signout');
        tab.signOut();
        await pendingSignOut.arrived;
        lateResponse.open();
        await outcome;

        expect(server.count('post /auth/refresh')).toBe(0);
        expect(tab.auth.getState().token).toBeNull();
        expect(localStorage.getItem('auth_token')).toBeNull();
        pendingSignOut.open();
    });
});

describe('late refresh from a previous session', () => {
    async function switchToBDuringRefreshOfA(tab: Tab) {
        tab.expireToken();
        const refreshOfA = server.gate('/auth/refresh');
        const outcome = expect(tab.api.get('/wallet')).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await refreshOfA.arrived;
        tab.signOut();
        await tab.signIn('B');
        refreshOfA.open();
        await outcome;
        await flush();
    }

    it('cannot sign B out when it is rejected', async () => {
        const tab = await tabSignedInAsA();
        server.revokeRefreshToken(server.cookie);

        await switchToBDuringRefreshOfA(tab);

        expect(tab.auth.getState().user?.id).toBe('B');
        expect(localStorage.getItem('auth_token')).toMatch(/^access-B/);
        expect(server.cookie).toMatch(/^refresh-B/);
    });

    it("cannot replace B's token or refresh cookie when it succeeds", async () => {
        const tab = await tabSignedInAsA();

        await switchToBDuringRefreshOfA(tab);

        expect(localStorage.getItem('auth_token')).toMatch(/^access-B/);
        expect(server.cookie).toMatch(/^refresh-B/);
        tab.expireToken();
        expect(servedAs(await tab.api.get('/wallet'))).toBe('B');
    });

    it.each([
        ['succeeds', false],
        ['is rejected', true],
    ])('is ignored by the auth store itself when it %s', async (_name, isRejected) => {
        // Bypasses request cancellation: the store guard must hold on its own.
        const tab = await tabSignedInAsA();
        tab.expireToken();
        if (isRejected) server.revokeRefreshToken(server.cookie);
        const refreshOfA = server.gate('/auth/refresh');
        const outcome = expect(tab.auth.getState().refreshSession(null)).rejects.toMatchObject({
            name: 'AuthSessionStaleError',
        });
        await refreshOfA.arrived;

        const { bumpAuthSessionGeneration } = await import('@/shared/session/authSessionGeneration');
        bumpAuthSessionGeneration();
        localStorage.setItem('auth_token', 'access-B-elsewhere');
        refreshOfA.open();
        await outcome;

        expect(localStorage.getItem('auth_token')).toBe('access-B-elsewhere');
        expect(server.count('post /auth/signout')).toBe(0);
    });

    it("does not hold up or fail B's own requests", async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const refreshOfA = server.gate('/auth/refresh');
        // Keep A's refresh pending by ignoring cancellation.
        const abort = vi.spyOn(AbortController.prototype, 'abort').mockImplementation(() => {});
        const outcome = expect(tab.api.get('/wallet')).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await refreshOfA.arrived;
        tab.signOut();
        await tab.signIn('B');
        tab.expireToken();

        expect(servedAs(await tab.api.get('/wallet'))).toBe('B');

        abort.mockRestore();
        refreshOfA.open();
        await outcome;
    });
});

describe('sign-in ordering', () => {
    it('waits for a pending sign-out so its response cannot clear the new cookie', async () => {
        const tab = await tabSignedInAsA();
        const pendingSignOut = server.gate('/auth/signout');
        tab.signOut();
        await pendingSignOut.arrived;

        const signingIn = tab.signIn('B');
        await flush();
        expect(server.count('post /auth/signin')).toBe(1);

        pendingSignOut.open();
        await signingIn;
        expect(server.cookie).toMatch(/^refresh-B/);
    });

    it('makes email verification wait for a pending sign-out too', async () => {
        const tab = await tabSignedInAsA();
        const pendingSignOut = server.gate('/auth/signout');
        tab.signOut();
        await pendingSignOut.arrived;

        const verifying = tab.auth.getState().verifyAndLogin('email-token');
        await flush();
        expect(server.count('get /auth/verify')).toBe(0);

        pendingSignOut.open();
        await verifying;
        expect(server.cookie).toMatch(/^refresh-B/);
    });

    it.each([
        ['fails', 500],
        ['times out', 0],
    ])('still signs in when the sign-out %s', async (_name, status) => {
        const tab = await tabSignedInAsA();
        server.override = (url) => (url === '/auth/signout' ? { status, data: {} } : null);
        tab.signOut();
        await tab.signIn('B');

        expect(server.timeouts.get('/auth/signout')).toBe(10_000);
        expect(tab.auth.getState().user?.id).toBe('B');
    });

    it('allows another attempt after a failed sign-in', async () => {
        const tab = await openTab();
        server.override = (url) => (url === '/auth/signin' ? { status: 500, data: {} } : null);
        await expect(tab.signIn('A')).rejects.toBeDefined();
        server.override = null;

        await tab.signIn('A');
        expect(tab.auth.getState().user?.id).toBe('A');
    });

    it("holds back a refresh until a running sign-in has settled, then drops the old session's", async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const signInOfB = server.gate('/auth/signin');
        const signingIn = tab.signIn('B');
        await signInOfB.arrived;

        const outcome = expect(tab.api.get('/wallet')).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await flush();
        signInOfB.open();
        await signingIn;
        await outcome;

        expect(server.count('post /auth/refresh')).toBe(0);
        expect(server.cookie).toMatch(/^refresh-B/);
    });

    it('does not deadlock when email verification itself returns 401', async () => {
        const tab = await openTab();
        server.override = (url) => (url === '/auth/verify' ? { status: 401, data: {} } : null);

        await expect(tab.auth.getState().verifyAndLogin('email-token')).rejects.toBeDefined();
        expect(server.count('post /auth/refresh')).toBe(0);
    });

    it.each(['login', 'verifyAndLogin'] as const)('%s clears stored data when the previous user is unknown', async (method) => {
        const tab = await tabSignedInAsA();
        tab.auth.setState({ user: null });
        tab.transport.setState({ myTickets: [{ ticket_id: 'ticket-of-A' } as never] });

        await (method === 'login' ? tab.signIn('B') : tab.auth.getState().verifyAndLogin('email-token'));

        expect(tab.auth.getState().user?.id).toBe('B');
        expect(tab.transport.getState().myTickets).toEqual([]);
    });
});

describe('refresh within one session', () => {
    it('is shared by concurrent requests, which are all retried', async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();

        const responses = await Promise.all(['/one', '/two', '/three'].map((url) => tab.api.get(url)));

        expect(responses.map(servedAs)).toEqual(['A', 'A', 'A']);
        expect(server.count('post /auth/refresh')).toBe(1);
        expect(tab.auth.getState().user?.id).toBe('A');
    });

    it('signs out and settles every request when the refresh token is rejected', async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        server.revokeRefreshToken(server.cookie);

        const results = await Promise.allSettled([tab.api.get('/one'), tab.api.get('/two')]);

        for (const result of results) {
            expect(result).toMatchObject({
                status: 'rejected',
                reason: { code: 'SESSION_REFRESH_FAILED', message: 'Your session has expired. Please log in again' },
            });
        }
        expect(tab.auth.getState().token).toBeNull();
    });
});

describe('refresh answered by something other than the backend', () => {
    it.each<[string, Reply]>([
        ['200 HTML', { status: 200, data: HTML, contentType: 'text/html' }],
        ['401 HTML', { status: 401, data: HTML, contentType: 'text/html' }],
        ['503 HTML', { status: 503, data: HTML, contentType: 'text/html' }],
        ['500 JSON', { status: 500, data: { success: false, error: { code: 'DATABASE_ERROR', message: RAW_ERROR } } }],
        ['an empty body', { status: 200, data: null }],
    ])('keeps the session, settles every request and recovers after %s', async (_name, reply) => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const safeMessage = "We couldn't refresh your session. Please try again.";
        server.override = (url) => (url === '/auth/refresh' ? reply : null);

        const results = await Promise.allSettled([tab.api.get('/one'), tab.api.get('/two')]);

        for (const result of results) {
            expect(result).toMatchObject({
                status: 'rejected',
                reason: { code: 'SESSION_REFRESH_FAILED', message: safeMessage },
            });
        }
        expect(tab.auth.getState()).toMatchObject({ user: { id: 'A' }, error: safeMessage });

        server.override = null;
        expect(servedAs(await tab.api.get('/one'))).toBe('A');
    });

    it('rejects a retry that returns HTML without refreshing again', async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const isRetry = () => server.count('post /auth/refresh') > 0;
        server.override = (url) =>
            url === '/one' && isRetry() ? { status: 200, data: HTML, contentType: 'text/html' } : null;

        await expect(tab.api.get('/one')).rejects.toMatchObject({ code: 'UNEXPECTED_HTML_RESPONSE' });

        expect(server.count('post /auth/refresh')).toBe(1);
        expect(tab.auth.getState().user?.id).toBe('A');
    });
});

describe('Web Locks', () => {
    /** The second tab needs a refresh while the first tab's response is still on its way. */
    async function refreshInTwoTabs(refreshesSentMeanwhile: number) {
        const first = await tabSignedInAsA();
        const second = await openTab();
        expect(second.api).not.toBe(first.api);
        first.expireToken();

        const firstRefresh = server.gate('/auth/refresh');
        const fromFirst = first.api.get('/wallet');
        await firstRefresh.arrived;
        const fromSecond = second.api.get('/wallet');
        const results = Promise.allSettled([fromFirst, fromSecond]);
        await vi.waitFor(() => expect(server.count('get /wallet')).toBe(2));
        await vi.waitFor(() => expect(server.count('post /auth/refresh')).toBe(refreshesSentMeanwhile));
        await flush();
        firstRefresh.open();
        return results;
    }

    it('without the lock, two tabs reuse one refresh token and lose the session', async () => {
        const results = await refreshInTwoTabs(2);

        expect(results.map((result) => result.status)).toEqual(['rejected', 'rejected']);
        expect(localStorage.getItem('auth_token')).toBeNull();
    });

    it('with the lock, the second tab adopts the token the first one stored', async () => {
        setWebLocks(createWebLocks());

        const results = await refreshInTwoTabs(1);

        expect(results.map((result) => result.status)).toEqual(['fulfilled', 'fulfilled']);
        expect(server.count('post /auth/refresh')).toBe(1);
        expect(localStorage.getItem('auth_token')).toMatch(/^access-A/);
    });

    it('sends no refresh when the user signs out while waiting for the lock', async () => {
        let grantLock = () => {};
        let markWaiting = () => {};
        const waiting = new Promise<void>((resolve) => (markWaiting = resolve));
        setWebLocks({
            request: async (_name: string, callback: () => Promise<unknown>) => {
                const granted = new Promise<void>((resolve) => (grantLock = resolve));
                markWaiting();
                await granted;
                return callback();
            },
        });
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const outcome = expect(tab.api.get('/wallet')).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await waiting;

        tab.signOut();
        grantLock();
        await outcome;

        expect(server.count('post /auth/refresh')).toBe(0);
        expect(tab.auth.getState().token).toBeNull();
    });
});
