// Reports a blank page: the app's code did not load, or failed before src/lib/report.ts
// could start. It must not depend on that code, and must work in old browsers.
(function () {
    var assets = window.location.origin + '/assets/';
    var sent = false;
    window.addEventListener('error', function (event) {
        var source = (event.target && event.target.src) || event.filename || '';
        if (window.gikiStarted || sent || source.indexOf(assets) !== 0) return;
        sent = true;
        fetch('/api/frontend/status', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: '{"kind":"load_failed"}',
            credentials: 'omit',
            referrerPolicy: 'no-referrer',
            keepalive: true
        }).catch(function () {});
    }, true); // a script that does not load reports only in the capture phase
})();
