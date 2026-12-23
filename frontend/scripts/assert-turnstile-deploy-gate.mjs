import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { assertTurnstileSiteKey } from './assert-turnstile-site-key.mjs';

const TEST_SITE_KEY = '1x00000000000000000000AA';

function expectProductionKeyFailure(siteKey, pattern) {
    try {
        assertTurnstileSiteKey(siteKey, { production: true });
    } catch (error) {
        const message = error instanceof Error ? error.message : String(error);
        if (pattern.test(message)) {
            return;
        }
        throw error;
    }
    throw new Error(`production Turnstile check accepted ${siteKey || 'an empty site key'}`);
}

export function assertBackendWaitsForFrontend(workflowText) {
    const normalized = workflowText.replace(/\r\n/g, '\n');
    const backendJob = normalized.split(/\n {2}build-backend:\n/)[1]?.split(/\n {2}[a-z0-9-]+:/)[0];
    if (!backendJob) {
        throw new Error('deploy.yml is missing the build-backend job');
    }
    const waitsForFrontend =
        /(?:^|\n)\s*needs:\s*\[?\s*build-frontend\s*\]?/.test(backendJob) ||
        /(?:^|\n)\s*needs:\s*\n\s*-\s*build-frontend\b/.test(backendJob);
    if (!waitsForFrontend) {
        throw new Error('build-backend must wait for build-frontend before publishing');
    }
}

export function assertTurnstileDeployGate(workflowText) {
    expectProductionKeyFailure('', /required/);
    expectProductionKeyFailure(TEST_SITE_KEY, /test key/);
    assertBackendWaitsForFrontend(workflowText);
}

function loadDeployWorkflow() {
    const here = dirname(fileURLToPath(import.meta.url));
    const candidates = [
        resolve(process.cwd(), '.github/workflows/deploy.yml'),
        resolve(process.cwd(), '../.github/workflows/deploy.yml'),
        resolve(here, '../../.github/workflows/deploy.yml'),
    ];
    for (const candidate of candidates) {
        try {
            return readFileSync(candidate, 'utf8');
        } catch {
            // Try the next known location.
        }
    }
    throw new Error('Could not read .github/workflows/deploy.yml');
}

const isDirectRun = process.argv[1] && process.argv[1].endsWith('assert-turnstile-deploy-gate.mjs');
if (isDirectRun) {
    try {
        assertTurnstileDeployGate(loadDeployWorkflow());
    } catch (error) {
        console.error(error instanceof Error ? error.message : error);
        process.exit(1);
    }
}
