import { AxiosError, type AxiosResponse, type InternalAxiosRequestConfig } from 'axios';
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { createWebLocks, setWebLocks } from '@/test/webLocks';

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
        /** Profile fields sent with refreshed tokens. The backend sends no real profile. */
        refreshProfile: {} as object,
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
        const auth = { access_token: next.access, expires_at: 1 };
        return { status: 200, data: { success: true, data: { ...server.refreshProfile, auth } }, cookie: next.refresh };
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
        if (url === '/auth/me') {
            return { status: 200, data: { success: true, data: { id: account, name: account, email: account, user_type: 'STUDENT' } } };
        }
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

/**
 * Loads a fresh copy of the app's modules, as a separate browser tab would.
 * Lazy imports resolve to the newest copy, so a tab that has to refresh must send its refresh
 * before another tab opens. Otherwise it would silently run the other tab's modules.
 */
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
/** Long enough for any request that is not held by a gate or a lock to finish. */
const settle = () => new Promise((resolve) => setTimeout(resolve, 30));

// The first load compiles the app's modules, which can take seconds on a busy machine. Do it here so
// that it does not count towards the first test's time limit.
beforeAll(async () => {
    await openTab();
}, 60_000);

beforeEach(() => {
    localStorage.clear();
    ({ server, adapter } = createServer());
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

    it("does not affect B's own requests when cancelling it came too late", async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const refreshOfA = server.gate('/auth/refresh');
        const abort = vi.spyOn(AbortController.prototype, 'abort').mockImplementation(() => {});
        const outcome = expect(tab.api.get('/wallet')).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await refreshOfA.arrived;
        tab.signOut();
        const signingIn = tab.signIn('B');
        refreshOfA.open();
        await signingIn;
        await outcome;
        abort.mockRestore();
        tab.expireToken();

        expect(servedAs(await tab.api.get('/wallet'))).toBe('B');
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
    it('let the second tab adopt the token the first one stored', async () => {
        const first = await tabSignedInAsA();
        first.expireToken();
        const firstRefresh = server.gate('/auth/refresh');
        const fromFirst = first.api.get('/wallet');
        await firstRefresh.arrived;
        const second = await openTab();
        expect(second.api).not.toBe(first.api);
        const fromSecond = second.api.get('/wallet');
        await settle();
        firstRefresh.open();

        expect([servedAs(await fromFirst), servedAs(await fromSecond)]).toEqual(['A', 'A']);
        expect(server.count('post /auth/refresh')).toBe(1);
        expect(localStorage.getItem('auth_token')).toMatch(/^access-A/);
    });

    it('sends no refresh when the user signs out while waiting for the lock', async () => {
        const locks = createWebLocks();
        const request = vi.spyOn(locks, 'request');
        setWebLocks(locks);
        const tab = await tabSignedInAsA();
        const lockName = request.mock.calls[0]?.[0] ?? 'giki-wallet:refresh-access-token';
        let releaseLock = () => {};
        const held = locks.request(lockName, () => new Promise<void>((resolve) => (releaseLock = resolve)));
        request.mockClear();
        tab.expireToken();
        const outcome = expect(tab.api.get('/wallet')).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await vi.waitFor(() => expect(request).toHaveBeenCalledTimes(1));

        tab.signOut();
        releaseLock();
        await held;
        await outcome;

        expect(server.count('post /auth/refresh')).toBe(0);
        expect(tab.auth.getState().token).toBeNull();
    });
});

describe('a browser without Web Locks', () => {
    beforeEach(() => setWebLocks(undefined));

    it("never uses A's credentials for B after a delayed refresh of A", async () => {
        const first = await tabSignedInAsA();
        first.expireToken();
        const refreshOfA = server.gate('/auth/refresh');
        const fromA = Promise.allSettled([first.api.get('/wallet')]);
        await settle();
        const second = await openTab();
        await second.signIn('B');
        refreshOfA.open();
        await fromA;
        await settle();
        expect(second.auth.getState().user?.id).toBe('B');
        expect(servedAs(await second.api.get('/wallet'))).toBe('B');

        // B's next authenticated request after the access token expires.
        second.expireToken();
        const [next] = await Promise.allSettled([second.api.get('/wallet')]);

        expect(next.status === 'fulfilled' ? `served as ${servedAs(next.value)}` : next.reason).toMatchObject({
            code: 'SESSION_REFRESH_FAILED',
            message: 'Your session has expired. Please log in again',
        });
        expect(second.auth.getState()).toMatchObject({ user: null, token: null });
        expect(server.count('post /auth/refresh')).toBe(0);

        await second.signIn('B');
        expect(servedAs(await second.api.get('/wallet'))).toBe('B');
    });

    it('asks for sign-in when the access token expired before startup', async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const reloaded = await openTab();
        await reloaded.auth.getState().loadMe();

        expect(reloaded.auth.getState()).toMatchObject({ initialized: true, user: null, token: null });
        expect(server.count('post /auth/refresh')).toBe(0);
    });

    it('settles every request when the session ends', async () => {
        const tab = await tabSignedInAsA();
        tab.expireToken();
        const results = await Promise.allSettled([tab.api.get('/one'), tab.api.get('/two')]);

        expect(results.map((result) => result.status)).toEqual(['rejected', 'rejected']);
        expect(tab.auth.getState().token).toBeNull();
    });

    it("does not sign B out when A's late 401 arrives", async () => {
        const first = await tabSignedInAsA();
        first.expireToken();
        const lateResponse = server.gate(HOLDS);
        const outcome = expect(first.api.delete(HOLDS)).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await lateResponse.arrived;
        const second = await openTab();
        await second.signIn('B');
        lateResponse.open();
        await outcome;

        expect(server.holds.B).toBe(2);
        expect(servedAs(await second.api.get('/wallet'))).toBe('B');
    });
});

describe('two tabs sharing one refresh cookie', () => {
    let first: Tab;
    let second: Tab;

    beforeEach(async () => {
        first = await tabSignedInAsA();
    });

    async function openSecondTab() {
        second = await openTab();
        expect(second.api).not.toBe(first.api);
    }

    /** Leaves the first tab's refresh of A waiting for its response, then opens the second tab. */
    async function startRefreshOfA(urls = ['/wallet']) {
        first.expireToken();
        const response = server.gate('/auth/refresh');
        const request = Promise.allSettled(urls.map((url) => first.api.get(url)));
        await response.arrived;
        await openSecondTab();
        return { response, request };
    }

    async function expectBStaysSignedIn() {
        await settle();
        expect(server.cookie).toMatch(/^refresh-B/);
        expect(localStorage.getItem('auth_token')).toMatch(/^access-B/);
        expect(second.auth.getState().user?.id).toBe('B');

        // The cookie must still work: B's next refresh has to return B's data.
        second.expireToken();
        expect(servedAs(await second.api.get('/wallet'))).toBe('B');
        expect(second.auth.getState().user?.id).toBe('B');
        expect(server.cookie).toMatch(/^refresh-B/);
    }

    const signInMethods: [string, () => Promise<void>][] = [
        ['sign-in', () => second.signIn('B')],
        ['email verification', () => second.auth.getState().verifyAndLogin('email-token')],
    ];

    it.each(signInMethods)("a delayed refresh success cannot replace B's cookie after %s", async (_name, signInAsB) => {
        const refreshOfA = await startRefreshOfA();
        const signingIn = signInAsB();
        await settle();
        refreshOfA.response.open();
        await Promise.all([signingIn, refreshOfA.request]);

        await expectBStaysSignedIn();
    });

    it.each(signInMethods)("a delayed refresh 401 cannot clear B's cookie after %s", async (_name, signInAsB) => {
        server.revokeRefreshToken(server.cookie);
        const refreshOfA = await startRefreshOfA();
        const signingIn = signInAsB();
        await settle();
        refreshOfA.response.open();
        const [, [resultOfA]] = await Promise.all([signingIn, refreshOfA.request]);

        expect(resultOfA.status).toBe('rejected');
        await expectBStaysSignedIn();
    });

    it("a sign-out that waited for B's sign-in does not clear B's cookie", async () => {
        await openSecondTab();
        const signInOfB = server.gate('/auth/signin');
        const signingIn = second.signIn('B');
        await signInOfB.arrived;
        first.signOut();
        await settle();
        signInOfB.open();
        await signingIn;

        await expectBStaysSignedIn();
        expect(server.count('post /auth/signout')).toBe(0);
    });

    it("a delayed refresh cannot restore A's cookie after sign-out in the other tab", async () => {
        const refreshOfA = await startRefreshOfA();
        second.signOut();
        await settle();
        refreshOfA.response.open();
        const [resultOfA] = await refreshOfA.request;
        await settle();

        expect(resultOfA).toMatchObject({ status: 'rejected', reason: { name: 'AuthSessionStaleError' } });
        expect(server.count('post /auth/signout')).toBe(1);
        expect(server.cookie).toBeNull();
        expect(localStorage.getItem('auth_token')).toBeNull();
    });

    it("does not replay A's delayed request with B's credentials", async () => {
        first.expireToken();
        const lateResponse = server.gate(HOLDS);
        const outcome = expect(first.api.delete(HOLDS)).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await lateResponse.arrived;
        await openSecondTab();
        await second.signIn('B');
        lateResponse.open();
        await outcome;

        expect(server.count(`delete ${HOLDS}`)).toBe(1);
        expect(server.count('post /auth/refresh')).toBe(0);
        expect(server.holds.B).toBe(2);
        await expectBStaysSignedIn();
    });

    it('does not deadlock when a tab signs in while its own refresh waits for the lock', async () => {
        server.revokeRefreshToken(server.cookie);
        const refreshOfA = await startRefreshOfA();
        const waiting = Promise.allSettled([second.api.get('/wallet')]);
        await settle();
        const signingIn = second.signIn('B');
        await settle();
        refreshOfA.response.open();
        await signingIn;
        const [result] = await waiting;

        expect(result).toMatchObject({ status: 'rejected', reason: { name: 'AuthSessionStaleError' } });
        expect(server.count('post /auth/refresh')).toBe(1);
        await expectBStaysSignedIn();
    });

    it('shares one refresh between concurrent requests in both tabs', async () => {
        const urls = ['/one', '/two', '/three'];
        const refreshOfA = await startRefreshOfA(urls);
        const fromSecond = Promise.all(urls.map((url) => second.api.get(url)));
        await settle();
        refreshOfA.response.open();

        const fromFirst = (await refreshOfA.request).map((result) => result.status === 'fulfilled' && servedAs(result.value));
        expect(fromFirst).toEqual(['A', 'A', 'A']);
        expect((await fromSecond).map(servedAs)).toEqual(['A', 'A', 'A']);
        expect(server.count('post /auth/refresh')).toBe(1);
        expect(server.cookie).toMatch(/^refresh-A/);
    });

    it('keeps the session, settles every request and frees the lock after a transient failure', async () => {
        first.expireToken();
        server.override = (url) => (url === '/auth/refresh' ? { status: 503, data: {} } : null);
        const results = await Promise.allSettled([first.api.get('/one'), first.api.get('/two')]);

        expect(results.map((result) => result.status)).toEqual(['rejected', 'rejected']);
        expect(first.auth.getState().user?.id).toBe('A');
        expect(server.cookie).toMatch(/^refresh-A/);
        expect(server.count('post /auth/signout')).toBe(0);

        server.override = null;
        expect(servedAs(await first.api.get('/one'))).toBe('A');
        await openSecondTab();
        await second.signIn('B');
        await expectBStaysSignedIn();
    });
});

// Storage events reach other tabs late, and never in these tests, so a tab keeps showing the
// previous user until something makes it catch up.
describe('a tab that has not noticed an account switch in another tab', () => {
    let stale: Tab;
    let other: Tab;

    beforeEach(async () => {
        stale = await tabSignedInAsA();
        stale.transport.setState({ activeHolds: [{ id: 'hold-of-A' } as never] });
        other = await openTab();
    });

    it("does not release B's holds, and catches up without replaying the action", async () => {
        await other.signIn('B');
        expect(stale.auth.getState().user?.id).toBe('A');

        await expect(stale.transport.getState().releaseAllHolds()).resolves.toBe(false);
        await settle();

        expect(server.count(`delete ${HOLDS}`)).toBe(0);
        expect(server.holds.B).toBe(2);
        expect(stale.auth.getState()).toMatchObject({ user: { id: 'B' }, initialized: true });
        expect(stale.transport.getState().activeHolds).toEqual([]);

        // Once the tab shows B, its actions work again.
        expect(servedAs(await stale.api.get('/wallet'))).toBe('B');
    });

    it('sends nothing for a user who signed out in the other tab', async () => {
        other.signOut();
        await expect(stale.api.delete(HOLDS)).rejects.toMatchObject({ name: 'AuthSessionStaleError' });
        await settle();

        expect(server.count(`delete ${HOLDS}`)).toBe(0);
        expect(stale.auth.getState()).toMatchObject({ user: null, token: null, initialized: true });
    });

    it("does not adopt B's token while it still shows A", async () => {
        const tokenOfA = stale.auth.getState().token;
        await other.signIn('B');

        await expect(stale.auth.getState().refreshSession(tokenOfA)).rejects.toMatchObject({
            name: 'AuthSessionStaleError',
        });

        expect(stale.auth.getState()).toMatchObject({ user: { id: 'A' }, token: tokenOfA });
        expect(server.count('post /auth/refresh')).toBe(0);
        await expect(stale.transport.getState().releaseAllHolds()).resolves.toBe(false);
        expect(server.count(`delete ${HOLDS}`)).toBe(0);
    });

    it('can still sign in', async () => {
        await other.signIn('B');
        await stale.signIn('A');

        expect(stale.auth.getState().user?.id).toBe('A');
        expect(servedAs(await stale.api.get('/wallet'))).toBe('A');
    });

    it('still acts for A when the other tab only refreshed the token', async () => {
        const tokenOfA = stale.auth.getState().token;
        other.expireToken();
        await other.api.get('/wallet');
        expect(localStorage.getItem('auth_token')).not.toBe(tokenOfA);
        expect(stale.auth.getState().token).toBe(tokenOfA);

        await expect(stale.transport.getState().releaseAllHolds()).resolves.toBe(true);

        expect(server.count(`delete ${HOLDS}`)).toBe(1);
        expect(server.holds).toEqual({ A: 0, B: 2 });
        expect(server.count('post /auth/refresh')).toBe(1);
        expect(stale.auth.getState().user?.id).toBe('A');
    });

    it('starts up as B when the switch happens before its profile is requested', async () => {
        const starting = other;
        await stale.signIn('B');
        const startedWithoutUser = vi.fn();
        starting.auth.subscribe((state) => {
            if (state.initialized && !state.user) startedWithoutUser();
        });
        const profileOfB = server.gate('/auth/me');
        await starting.auth.getState().loadMe();
        await profileOfB.arrived;
        expect(starting.auth.getState().initialized).toBe(false);
        profileOfB.open();
        await settle();

        expect(startedWithoutUser).not.toHaveBeenCalled();
        expect(starting.auth.getState()).toMatchObject({ user: { id: 'B' }, initialized: true });
    });
});

describe('a top-up when the session ends', () => {
    async function tabWithTopUp(status: 'confirming' | 'failed') {
        const tab = await openTab();
        const { useWalletModuleStore: wallet } = await import('@/client/modules/wallet/store');
        await tab.signIn('A');
        wallet.getState().setMobileNumber('03001234567');
        wallet.setState({ status, txnRefNo: 'txn-of-A', balance: 500 });
        return { tab, wallet, key: wallet.getState().formData.idempotency_key };
    }

    it('keeps an open payment and its key for the same user, but not their balance', async () => {
        const { tab, wallet, key } = await tabWithTopUp('confirming');
        tab.expireToken();
        server.revokeRefreshToken(server.cookie);
        await expect(tab.api.get('/wallet')).rejects.toBeDefined();
        expect(tab.auth.getState().user).toBeNull();
        expect(wallet.getState().balance).toBe(0);

        await tab.signIn('A');

        expect(wallet.getState()).toMatchObject({
            status: 'confirming',
            txnRefNo: 'txn-of-A',
            formData: { idempotency_key: key, mobile_number: '03001234567' },
        });
    });

    it.each([
        ['after a sign-out', true],
        ['directly', false],
    ])('drops an open payment when another user signs in %s', async (_name, signsOutFirst) => {
        const { tab, wallet, key } = await tabWithTopUp('confirming');
        if (signsOutFirst) tab.signOut();
        await tab.signIn('B');

        expect(wallet.getState()).toMatchObject({ status: 'idle', txnRefNo: null, balance: 0 });
        expect(wallet.getState().formData.mobile_number).toBe('');
        expect(wallet.getState().formData.idempotency_key).not.toBe(key);
    });

    it('clears a finished payment as soon as the session ends', async () => {
        const { tab, wallet, key } = await tabWithTopUp('failed');
        tab.signOut();

        expect(wallet.getState()).toMatchObject({ status: 'idle', txnRefNo: null });
        expect(wallet.getState().formData.mobile_number).toBe('');
        expect(wallet.getState().formData.idempotency_key).not.toBe(key);
    });
});

describe('profile after a refresh', () => {
    const blankProfile = { id: '00000000-0000-0000-0000-000000000000', name: '', email: '', user_type: '' };

    describe.each([
        ['only tokens', {}],
        ['a blank profile', blankProfile],
    ])('that returns %s', (_name, profile) => {
        beforeEach(() => {
            server.refreshProfile = profile;
        });

        it('keeps the signed-in user', async () => {
            const tab = await tabSignedInAsA();
            const user = tab.auth.getState().user;
            tab.expireToken();
            await tab.api.get('/wallet');

            expect(tab.auth.getState().user).toEqual(user);
        });

        it('loads the user before startup completes', async () => {
            await tabSignedInAsA();
            const reloaded = await openTab();
            reloaded.expireToken();
            const startedWithoutUser = vi.fn();
            reloaded.auth.subscribe((state) => {
                if (state.initialized && !state.user) startedWithoutUser();
            });
            await reloaded.auth.getState().loadMe();

            expect(startedWithoutUser).not.toHaveBeenCalled();
            expect(reloaded.auth.getState()).toMatchObject({ initialized: true, user: { id: 'A', name: 'A' } });
            expect(reloaded.auth.getState().token).toBe(localStorage.getItem('auth_token'));
        });
    });

    it('finishes startup when the profile still fails to load after a refresh', async () => {
        await tabSignedInAsA();
        const reloaded = await openTab();
        reloaded.expireToken();
        server.override = (url) =>
            url === '/auth/me' && server.count('post /auth/refresh') > 0 ? { status: 503, data: {} } : null;
        await reloaded.auth.getState().loadMe();

        expect(reloaded.auth.getState().initialized).toBe(true);
        expect(localStorage.getItem('auth_token')).toMatch(/^access-A/);
    });
});
