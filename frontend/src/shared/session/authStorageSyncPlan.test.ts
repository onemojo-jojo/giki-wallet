import { describe, expect, it } from 'vitest';
import { planSyncAuthTokenFromStorage } from './authStorageSyncPlan';

const OLD_TOKEN = 'access_old';
const NEW_TOKEN = 'access_new';
const GEN_A = 'gen-a';
const GEN_B = 'gen-b';

describe('planSyncAuthTokenFromStorage', () => {
    it('generation event before token event (cross-tab login)', () => {
        const generationFirst = planSyncAuthTokenFromStorage({
            storedToken: OLD_TOKEN,
            remoteGeneration: GEN_B,
            localGeneration: GEN_A,
            token: OLD_TOKEN,
            hasUser: true,
            initialized: true,
            tokenAdoptedBeforeGenerationSync: false,
        });
        expect(generationFirst).toEqual({
            kind: 'session_generation_advance',
            adoptToken: OLD_TOKEN,
            clearUser: true,
            initialized: false,
            loadIdentity: false,
        });

        const tokenSecond = planSyncAuthTokenFromStorage({
            storedToken: NEW_TOKEN,
            remoteGeneration: GEN_B,
            localGeneration: GEN_B,
            token: OLD_TOKEN,
            hasUser: false,
            initialized: false,
            tokenAdoptedBeforeGenerationSync: false,
        });
        expect(tokenSecond).toEqual({
            kind: 'access_token_refresh',
            loadIdentity: true,
        });
    });

    it('token event before generation event (cross-tab account switch)', () => {
        const tokenFirst = planSyncAuthTokenFromStorage({
            storedToken: NEW_TOKEN,
            remoteGeneration: GEN_A,
            localGeneration: GEN_A,
            token: OLD_TOKEN,
            hasUser: true,
            initialized: true,
            tokenAdoptedBeforeGenerationSync: false,
        });
        expect(tokenFirst).toEqual({
            kind: 'access_token_refresh',
            loadIdentity: false,
        });

        const generationSecond = planSyncAuthTokenFromStorage({
            storedToken: NEW_TOKEN,
            remoteGeneration: GEN_B,
            localGeneration: GEN_A,
            token: NEW_TOKEN,
            hasUser: true,
            initialized: true,
            tokenAdoptedBeforeGenerationSync: true,
        });
        expect(generationSecond).toEqual({
            kind: 'session_generation_advance',
            adoptToken: NEW_TOKEN,
            clearUser: true,
            initialized: false,
            loadIdentity: true,
        });
    });

    it('ordinary token refresh with unchanged generation', () => {
        const plan = planSyncAuthTokenFromStorage({
            storedToken: NEW_TOKEN,
            remoteGeneration: GEN_A,
            localGeneration: GEN_A,
            token: OLD_TOKEN,
            hasUser: true,
            initialized: true,
            tokenAdoptedBeforeGenerationSync: false,
        });
        expect(plan).toEqual({
            kind: 'access_token_refresh',
            loadIdentity: false,
        });
    });

    it('generation-first with new token already in storage adopts and loads identity', () => {
        const plan = planSyncAuthTokenFromStorage({
            storedToken: NEW_TOKEN,
            remoteGeneration: GEN_B,
            localGeneration: GEN_A,
            token: OLD_TOKEN,
            hasUser: true,
            initialized: true,
            tokenAdoptedBeforeGenerationSync: false,
        });
        expect(plan).toEqual({
            kind: 'session_generation_advance',
            adoptToken: NEW_TOKEN,
            clearUser: true,
            initialized: false,
            loadIdentity: true,
        });
    });
});