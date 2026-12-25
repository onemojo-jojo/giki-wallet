const TEST_SITE_KEYS = new Set([
    '1x00000000000000000000AA',
    '2x00000000000000000000AB',
    '1x00000000000000000000BB',
    '2x00000000000000000000BB',
    '3x00000000000000000000FF',
]);

export function assertTurnstileSiteKey(siteKey, { production = false } = {}) {
    const value = (siteKey ?? '').trim();
    if (!production) {
        return;
    }
    if (!value) {
        throw new Error('VITE_TURNSTILE_SITE_KEY is required for production builds');
    }
    if (TEST_SITE_KEYS.has(value)) {
        throw new Error('VITE_TURNSTILE_SITE_KEY must not use a Cloudflare test key in production');
    }
}

const isDirectRun = process.argv[1] && process.argv[1].endsWith('assert-turnstile-site-key.mjs');
if (isDirectRun) {
    try {
        assertTurnstileSiteKey(process.env.VITE_TURNSTILE_SITE_KEY, {
            production: process.env.REQUIRE_PRODUCTION_TURNSTILE === '1',
        });
    } catch (error) {
        console.error(error instanceof Error ? error.message : error);
        process.exit(1);
    }
}
