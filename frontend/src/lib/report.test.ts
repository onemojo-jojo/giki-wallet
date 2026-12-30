import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const revision = 'a'.repeat(40);
const asset = `${window.location.origin}/assets/index.js`;
let request: ReturnType<typeof vi.fn>;
let listeners: [string, EventListener][];

async function start() {
    const report = await import('./report');
    report.startReporting();
    return report;
}
const kinds = () => request.mock.calls.map(([, init]) => JSON.parse(init.body).kind);

function failure(name: string, fields: object) {
    window.dispatchEvent(Object.assign(new Event(name), fields));
}
function errorFrom(file: string, error: Error) {
    error.stack = `${error.name}: ${error.message}\n    at pay (${file}:1:2)`;
    return error;
}

beforeEach(() => {
    vi.resetModules(); // a new page load
    vi.stubEnv('PROD', true);
    vi.stubEnv('VITE_API_URL', '/api');
    vi.stubEnv('VITE_GIT_SHA', revision);
    request = vi.fn().mockResolvedValue(new Response(null, { status: 204 }));
    vi.stubGlobal('fetch', request);
    vi.spyOn(console, 'error').mockImplementation(() => {});
    listeners = [];
    const add = window.addEventListener.bind(window);
    vi.spyOn(window, 'addEventListener').mockImplementation((name: string, listener: unknown) => {
        listeners.push([name, listener as EventListener]);
        add(name, listener as EventListener);
    });
});

afterEach(() => {
    vi.restoreAllMocks();
    listeners.forEach(([name, listener]) => window.removeEventListener(name, listener));
    vi.unstubAllEnvs();
    vi.unstubAllGlobals();
});

describe('error reporting', () => {
    it('sends only the kind and the version, without cookies or the page address', async () => {
        const { reportCrash } = await start();
        reportCrash(new Error('student@example.test paid with T2026'));

        expect(kinds()).toEqual(['started', 'crash']);
        for (const [url, init] of request.mock.calls) {
            expect(url).toBe('/api/frontend/status');
            expect(Object.keys(JSON.parse(init.body))).toEqual(['kind', 'revision']);
            expect(init).toMatchObject({ credentials: 'omit', referrerPolicy: 'no-referrer' });
            expect(init.headers).toEqual({ 'Content-Type': 'application/json' });
        }
        expect(JSON.stringify(request.mock.calls)).not.toMatch(/student|T2026/);
    });

    it('counts a page once, however often it fails', async () => {
        await start();
        for (let i = 0; i < 5; i++) failure('error', { filename: asset });
        expect(kinds()).toEqual(['started', 'script_error']);
    });

    it('ignores errors of browser extensions and other scripts', async () => {
        await start();
        failure('error', { filename: 'chrome-extension://abc/content.js' });
        failure('error', { filename: `${window.location.origin}/u/script.js` });
        failure('error', { filename: '' });
        failure('unhandledrejection', { reason: errorFrom('chrome-extension://abc/content.js', new TypeError('x')) });
        expect(kinds()).toEqual(['started']);
    });

    it('reports bugs in asynchronous code, but not failed API calls', async () => {
        await start();
        const { AppError } = await import('./errors');
        failure('unhandledrejection', { reason: errorFrom(asset, new AppError('NETWORK_ERROR', 'Network Error', 0)) });
        failure('unhandledrejection', { reason: 'canceled' });
        failure('unhandledrejection', { reason: undefined });
        expect(kinds()).toEqual(['started']);
        failure('unhandledrejection', { reason: errorFrom(asset, new TypeError('x is undefined')) });
        expect(kinds()).toEqual(['started', 'unhandled_rejection']);
    });

    it('does nothing during development, and survives an unreachable backend', async () => {
        request.mockRejectedValue(new TypeError('Failed to fetch'));
        await start();
        expect(kinds()).toEqual(['started']);

        vi.resetModules();
        vi.stubEnv('PROD', false);
        await start();
        expect(kinds()).toEqual(['started']);
    });
});
