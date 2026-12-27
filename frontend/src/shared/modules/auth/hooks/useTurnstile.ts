import { useState } from 'react';

export function useTurnstile() {
    const siteKey = import.meta.env.VITE_TURNSTILE_SITE_KEY ?? '';
    const [token, setToken] = useState<string | null>(null);
    const [widgetKey, setWidgetKey] = useState(0);

    const reset = () => {
        setToken(null);
        setWidgetKey((current) => current + 1);
    };

    return {
        siteKey,
        token,
        setToken,
        widgetKey,
        reset,
        ready: Boolean(siteKey && token),
    };
}
