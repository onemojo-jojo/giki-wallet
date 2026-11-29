import type { AuthResponse } from '@/shared/modules/auth/api';

export const NIL_AUTH_USER_ID = '00000000-0000-0000-0000-000000000000';

export type AuthUserIdentityFields = Pick<AuthResponse, 'id' | 'name' | 'email' | 'user_type'>;

/** True when the payload includes a real user profile, not backend zero-values. */
export function hasAuthUserIdentity(data: Partial<AuthUserIdentityFields>): data is AuthUserIdentityFields {
    const id = data.id?.trim();
    if (!id || id.toLowerCase() === NIL_AUTH_USER_ID) {
        return false;
    }
    if (!data.email?.trim() || !data.name?.trim() || !data.user_type?.trim()) {
        return false;
    }
    return true;
}