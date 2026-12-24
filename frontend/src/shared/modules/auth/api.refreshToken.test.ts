import { beforeEach, describe, expect, it, vi } from 'vitest';

const postMock = vi.fn();

vi.mock('@/lib/axios', () => ({
    apiClient: {
        post: (...args: unknown[]) => postMock(...args),
    },
}));

import { refreshToken } from '@/shared/modules/auth/api';

const auth = { access_token: 'from-server', expires_at: 1800 };

beforeEach(() => {
    postMock.mockReset();
});

describe('refreshToken (issue #41)', () => {
    it('returns the renewed tokens', async () => {
        postMock.mockResolvedValue({ data: { auth } });

        await expect(refreshToken()).resolves.toEqual({ auth });
        expect(postMock).toHaveBeenCalledTimes(1);
        expect(postMock.mock.calls[0][0]).toBe('/auth/refresh');
    });

    it.each([
        ['blank', { id: '00000000-0000-0000-0000-000000000000', name: '', email: '', user_type: '' }],
        ['complete', { id: 'user-1', name: 'Someone', email: 'a@example.com', user_type: 'STUDENT' }],
    ])('ignores a %s user profile sent by an older backend', async (_kind, profile) => {
        postMock.mockResolvedValue({ data: { ...profile, auth } });

        await expect(refreshToken()).resolves.toEqual({ auth });
    });
});
