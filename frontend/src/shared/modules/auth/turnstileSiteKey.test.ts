import { describe, expect, it } from 'vitest';
import { assertTurnstileSiteKey } from '../../../../scripts/assert-turnstile-site-key.mjs';

describe('assertTurnstileSiteKey', () => {
    it('allows local builds without a production key', () => {
        expect(() => assertTurnstileSiteKey('', { production: false })).not.toThrow();
        expect(() => assertTurnstileSiteKey('1x00000000000000000000AA', { production: false })).not.toThrow();
    });

    it('rejects a missing production site key', () => {
        expect(() => assertTurnstileSiteKey('', { production: true })).toThrow(/required/);
    });

    it('rejects Cloudflare test keys in production', () => {
        expect(() => assertTurnstileSiteKey('1x00000000000000000000AA', { production: true })).toThrow(/test key/);
    });

    it('accepts a non-test production site key', () => {
        expect(() => assertTurnstileSiteKey('real-site-key', { production: true })).not.toThrow();
    });
});
