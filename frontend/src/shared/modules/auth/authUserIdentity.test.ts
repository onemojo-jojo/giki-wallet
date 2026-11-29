import { describe, expect, it } from 'vitest';
import { hasAuthUserIdentity, NIL_AUTH_USER_ID } from '@/shared/modules/auth/authUserIdentity';

describe('hasAuthUserIdentity (issue #41)', () => {
    it('rejects the nil UUID used as a backend zero-value id', () => {
        expect(
            hasAuthUserIdentity({
                id: NIL_AUTH_USER_ID,
                name: 'Someone',
                email: 'a@example.com',
                user_type: 'STUDENT',
            }),
        ).toBe(false);
    });

    it('rejects empty identity fields', () => {
        expect(hasAuthUserIdentity({})).toBe(false);
        expect(hasAuthUserIdentity({ id: 'user-1' })).toBe(false);
    });

    it('accepts a complete user profile', () => {
        expect(
            hasAuthUserIdentity({
                id: 'user-1',
                name: 'Test User',
                email: 'test@example.com',
                user_type: 'STUDENT',
            }),
        ).toBe(true);
    });
});