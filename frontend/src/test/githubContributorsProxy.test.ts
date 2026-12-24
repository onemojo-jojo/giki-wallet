// @vitest-environment node
import http, { type IncomingHttpHeaders } from 'node:http';
import type { AddressInfo } from 'node:net';
import { createServer, type ProxyOptions, type ViteDevServer } from 'vite';
import { afterAll, beforeAll, beforeEach, describe, expect, it } from 'vitest';
import viteConfig from '../../vite.config';

type Received = { method?: string; url?: string; headers: IncomingHttpHeaders };

const received: Received[] = [];
const github = http.createServer((req, res) => {
    received.push({ method: req.method, url: req.url, headers: req.headers });
    res.setHeader('Content-Type', 'application/json');
    res.end('[]');
});
let vite: ViteDevServer;
let port: number;

const send = (path: string, method = 'GET', headers: Record<string, string> = {}) =>
    new Promise<number | undefined>((resolve, reject) => {
        http.request({ host: '127.0.0.1', port, path, method, headers }, (res) => {
            res.resume();
            res.on('end', () => resolve(res.statusCode));
        })
            .on('error', reject)
            .end();
    });

describe('development proxy for GitHub contributors', () => {
    beforeAll(async () => {
        await new Promise<void>((resolve) => github.listen(0, '127.0.0.1', resolve));
        const target = `http://127.0.0.1:${(github.address() as AddressInfo).port}`;

        // The real proxy rules, with only the GitHub address replaced by the mock.
        const proxy = Object.fromEntries(
            Object.entries(viteConfig.server?.proxy ?? {})
                .filter((entry): entry is [string, ProxyOptions] => typeof entry[1] !== 'string')
                .map(([path, options]) => [path, { ...options, target }]),
        );

        vite = await createServer({
            configFile: false,
            logLevel: 'silent',
            appType: 'custom',
            optimizeDeps: { noDiscovery: true },
            server: { host: '127.0.0.1', port: 0, hmr: false, ws: false, watch: null, proxy },
        });
        await vite.listen();
        port = (vite.httpServer?.address() as AddressInfo).port;
    });

    afterAll(async () => {
        await vite?.close();
        await new Promise((resolve) => github.close(resolve));
    });

    beforeEach(() => {
        received.length = 0;
    });

    it.each([
        ['a normal request', {}],
        ['a request with an Expect header', { Expect: '100-continue' }],
    ])('strips credentials and visitor query parameters from %s', async (_name, extra) => {
        const status = await send('/gh/contributors?page=9&token=secret', 'GET', {
            Cookie: 'refresh_token=secret',
            Authorization: 'Bearer secret',
            'X-Custom': 'secret',
            ...extra,
        });

        expect(status).toBe(200);
        expect(received).toHaveLength(1);
        expect(received[0]).toMatchObject({
            method: 'GET',
            url: '/repos/onemojo-jojo/giki-wallet/contributors?per_page=100',
            headers: { accept: 'application/vnd.github+json', 'user-agent': 'giki-wallet' },
        });
        expect(received[0].headers).not.toHaveProperty('cookie');
        expect(received[0].headers).not.toHaveProperty('authorization');
        expect(JSON.stringify(received[0])).not.toContain('secret');
    });

    it.each([
        ['POST', '/gh/contributors'],
        ['DELETE', '/gh/contributors'],
        ['HEAD', '/gh/contributors'],
        ['GET', '/gh/contributors/extra'],
        ['GET', '/gh/contributors-other'],
    ])('does not forward %s %s', async (method, path) => {
        expect(await send(path, method)).toBe(404);
        expect(received).toHaveLength(0);
    });
});
