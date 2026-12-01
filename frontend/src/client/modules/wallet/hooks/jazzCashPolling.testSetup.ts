import { afterEach } from 'vitest';
import { clearJazzCashStatusPolling } from './jazzCashPolling';

afterEach(() => {
    clearJazzCashStatusPolling();
});