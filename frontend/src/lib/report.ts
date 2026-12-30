// Tells the backend that something broke, so that a person hears about it. Only a fixed word
// and the version of the app are sent: no messages, stack traces, addresses or user data.
// The backend's list of kinds is in backend/internal/monitoring/frontend.go.
type Kind = 'started' | 'crash' | 'script_error' | 'unhandled_rejection';

declare global {
    interface Window {
        gikiStarted?: boolean;
    }
}

const sent = new Set<Kind>();

// Each kind is sent once per page load, so an error in a loop counts as one affected page.
function report(kind: Kind) {
    if (!import.meta.env.PROD || sent.has(kind)) return;
    sent.add(kind);
    const api = (import.meta.env.VITE_API_URL ?? '').replace(/\/$/, '');
    void fetch(`${api}/frontend/status`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ kind, revision: import.meta.env.VITE_GIT_SHA ?? '' }),
        credentials: 'omit',
        referrerPolicy: 'no-referrer',
        keepalive: true, // finishes even if the user closes the page
    }).catch(() => {});
}

// Browser extensions and other scripts on the page also cause errors.
const ownCode = () => `${window.location.origin}/assets/`;

function onError(event: ErrorEvent) {
    if (event.filename?.startsWith(ownCode())) report('script_error');
}

// A failed API call is an AppError, which the backend already counts. These are bugs.
function onRejection({ reason }: PromiseRejectionEvent) {
    const isBug = reason instanceof TypeError || reason instanceof ReferenceError || reason instanceof RangeError;
    if (isBug && reason.stack?.includes(ownCode())) report('unhandled_rejection');
}

export function startReporting() {
    window.gikiStarted = true; // from here on, public/boot-check.js does nothing
    window.addEventListener('error', onError);
    window.addEventListener('unhandledrejection', onRejection);
    report('started');
}

// For React's root: an error that replaced the page with CrashPage.
export function reportCrash(error: unknown) {
    console.error(error);
    report('crash');
}
