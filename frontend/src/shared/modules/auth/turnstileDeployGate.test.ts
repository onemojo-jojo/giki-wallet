import { describe, expect, it } from 'vitest';
import { assertBackendWaitsForFrontend, assertTurnstileDeployGate } from '../../../../scripts/assert-turnstile-deploy-gate.mjs';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

describe('assertTurnstileDeployGate', () => {
    it('rejects a backend publish that does not wait for the frontend build', () => {
        expect(() => assertBackendWaitsForFrontend(`
jobs:
  build-backend:
    runs-on: ubuntu-latest
  build-frontend:
    runs-on: ubuntu-latest
`)).toThrow(/wait for build-frontend/);
    });

    it('accepts a backend job that needs the frontend build', () => {
        expect(() => assertTurnstileDeployGate(`
jobs:
  build-backend:
    needs: [build-frontend]
    runs-on: ubuntu-latest
  build-frontend:
    runs-on: ubuntu-latest
`)).not.toThrow();
    });

    it('matches the current deploy workflow', () => {
        const workflow = readFileSync(resolve(__dirname, '../../../../../.github/workflows/deploy.yml'), 'utf8');
        expect(() => assertTurnstileDeployGate(workflow)).not.toThrow();
    });
});
