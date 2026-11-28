/**
 * Pure planner for cross-tab auth_token / auth_session_generation sync.
 * Used by authStore.syncAuthTokenFromStorage and unit tests for event ordering.
 */
export type SyncAuthStorageView = {
    storedToken: string | null;
    remoteGeneration: string;
    localGeneration: string;
    token: string | null;
    hasUser: boolean;
    initialized: boolean;
    /** Set when this tab adopted a new access token before generation caught up (token-first login). */
    tokenAdoptedBeforeGenerationSync: boolean;
};

export type SyncAuthStoragePlan =
    | { kind: 'cross_tab_sign_out'; bumpGenerationLocally: boolean }
    | {
          kind: 'session_generation_advance';
          adoptToken: string | null;
          clearUser: boolean;
          initialized: boolean;
          loadIdentity: boolean;
      }
    | { kind: 'access_token_refresh'; loadIdentity: boolean };

export function planSyncAuthTokenFromStorage(
    view: SyncAuthStorageView
): SyncAuthStoragePlan | null {
    const {
        storedToken,
        remoteGeneration,
        localGeneration,
        token,
        hasUser,
        initialized,
        tokenAdoptedBeforeGenerationSync,
    } = view;

    if (!storedToken && token) {
        return {
            kind: 'cross_tab_sign_out',
            bumpGenerationLocally: remoteGeneration === localGeneration,
        };
    }

    if (remoteGeneration !== localGeneration) {
        if (storedToken && storedToken !== token) {
            return {
                kind: 'session_generation_advance',
                adoptToken: storedToken,
                clearUser: true,
                initialized: false,
                loadIdentity: true,
            };
        }

        if (
            storedToken &&
            storedToken === token &&
            hasUser &&
            tokenAdoptedBeforeGenerationSync
        ) {
            return {
                kind: 'session_generation_advance',
                adoptToken: storedToken,
                clearUser: true,
                initialized: false,
                loadIdentity: true,
            };
        }

        return {
            kind: 'session_generation_advance',
            adoptToken: token,
            clearUser: true,
            initialized: storedToken ? false : true,
            loadIdentity: false,
        };
    }

    if (storedToken && storedToken !== token) {
        return {
            kind: 'access_token_refresh',
            loadIdentity: !hasUser || !initialized,
        };
    }

    return null;
}