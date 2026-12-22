import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import * as authApi from '@/shared/modules/auth/api';
import type { AuthResponse } from '@/shared/modules/auth/api';
import { useTransportStore } from '@/client/modules/transport/store';
import type { MyTicket } from '@/client/modules/transport/validators';
import { useAuthStore } from './authStore';

vi.mock('@/shared/modules/auth/api');

const deferred = <T,>() => {
    let resolve!: (value: T) => void;
    let reject!: (reason: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
        resolve = res;
        reject = rej;
    });
    return { promise, resolve, reject };
};

const authResponse = (name: string, token = `test-token-${name}`): AuthResponse => ({
    id: `student-${name}`,
    name: `Student ${name}`,
    email: `${name.toLowerCase()}@example.test`,
    user_type: 'STUDENT',
    auth: { access_token: token, expires_at: 0 },
});

const auth = () => useAuthStore.getState();

const signInAs = async (name: string, token?: string) => {
    vi.mocked(authApi.signIn).mockResolvedValueOnce(authResponse(name, token));
    await auth().login({ email: '', password: '', turnstile_token: '' });
};

/** Starts a refresh and returns once its request is in flight, with the response still pending. */
const startRefresh = async () => {
    const response = deferred<AuthResponse>();
    const sent = deferred<void>();
    vi.mocked(authApi.refreshToken).mockImplementationOnce(() => {
        sent.resolve();
        return response.promise;
    });
    const outcome = auth().refreshSession().then(
        () => 'resolved' as const,
        (error: unknown) => error
    );
    await sent.promise;
    return { response, outcome };
};

/** Everything a stale refresh must leave alone. */
const snapshot = () => ({
    auth: auth(),
    storedToken: localStorage.getItem('auth_token'),
    tickets: useTransportStore.getState().myTickets,
});

describe('authStore refreshSession', () => {
    beforeEach(() => {
        vi.resetAllMocks();
        vi.mocked(authApi.signOut).mockResolvedValue(undefined);
        vi.spyOn(console, 'error').mockImplementation(() => {});
        localStorage.clear();
        useAuthStore.setState(useAuthStore.getInitialState(), true);
        useTransportStore.setState(useTransportStore.getInitialState(), true);
    });

    afterEach(() => {
        vi.restoreAllMocks();
        localStorage.clear();
    });

    it('does not restore student A when the refresh succeeds after sign-out', async () => {
        await signInAs('A');
        const { response, outcome } = await startRefresh();
        auth().signOut();
        const before = snapshot();

        response.resolve(authResponse('A', 'test-token-A-late'));

        expect(await outcome).toBeInstanceOf(Error);
        expect(snapshot()).toEqual(before);
        expect(auth()).toMatchObject({ token: null, user: null });
        expect(localStorage.getItem('auth_token')).toBeNull();
    });

    it("keeps student B's token and identity when student A's refresh succeeds late", async () => {
        await signInAs('A');
        const { response, outcome } = await startRefresh();
        auth().signOut();
        await signInAs('B');
        const before = snapshot();

        response.resolve(authResponse('A', 'test-token-A-late'));

        expect(await outcome).toBeInstanceOf(Error);
        expect(snapshot()).toEqual(before);
        expect(auth()).toMatchObject({ token: 'test-token-B', user: { id: 'student-B' } });
        expect(localStorage.getItem('auth_token')).toBe('test-token-B');
    });

    it("keeps student B signed in, with their data, when student A's refresh fails late", async () => {
        await signInAs('A');
        const { response, outcome } = await startRefresh();
        auth().signOut();
        await signInAs('B');
        const ticketsB = [{ ticket_id: 'ticket-b' } as MyTicket];
        useTransportStore.setState({ myTickets: ticketsB });
        const before = snapshot();
        vi.mocked(authApi.signOut).mockClear();

        const failure = new Error('refresh rejected');
        response.reject(failure);

        expect(await outcome).toBe(failure);
        expect(snapshot()).toEqual(before);
        expect(auth()).toMatchObject({ token: 'test-token-B', user: { id: 'student-B' } });
        expect(localStorage.getItem('auth_token')).toBe('test-token-B');
        expect(useTransportStore.getState().myTickets).toEqual(ticketsB);
        expect(authApi.signOut).not.toHaveBeenCalled();
    });

    it('ignores a refresh from an earlier session of the same student', async () => {
        await signInAs('A');
        const { response, outcome } = await startRefresh();
        auth().signOut();
        await signInAs('A', 'test-token-A-second-login');
        const before = snapshot();

        response.resolve(authResponse('A', 'test-token-A-late'));

        expect(await outcome).toBeInstanceOf(Error);
        expect(snapshot()).toEqual(before);
        expect(auth().token).toBe('test-token-A-second-login');
    });

    it('updates the token without starting a new session when the session is unchanged', async () => {
        await signInAs('A');
        const generation = auth().sessionGeneration;
        const { response, outcome } = await startRefresh();

        response.resolve(authResponse('A', 'test-token-A-refreshed'));

        expect(await outcome).toBe('resolved');
        expect(auth()).toMatchObject({
            token: 'test-token-A-refreshed',
            user: { id: 'student-A' },
            error: null,
            initialized: true,
            sessionGeneration: generation,
        });
        expect(localStorage.getItem('auth_token')).toBe('test-token-A-refreshed');
    });

    it('signs out and rethrows when the refresh fails in the same session', async () => {
        await signInAs('A');
        const generation = auth().sessionGeneration;
        const { response, outcome } = await startRefresh();

        const failure = new Error('refresh rejected');
        response.reject(failure);

        expect(await outcome).toBe(failure);
        expect(authApi.signOut).toHaveBeenCalledTimes(1);
        expect(auth()).toMatchObject({ token: null, user: null, sessionGeneration: generation + 1 });
        expect(localStorage.getItem('auth_token')).toBeNull();
    });
});
