import { useQuery } from '@tanstack/react-query';
import axios from '@/lib/axios';

const REFRESH_INTERVAL_MS = 60_000;

// Admins switch this on and off from the Settings page. An unknown status counts as "not down":
// the backend still refuses new top-ups, so a failed check never locks the page by mistake.
export const useJazzCashDown = (enabled = true) => {
    const { data, isError, refetch } = useQuery({
        queryKey: ['jazzcash-banner'],
        queryFn: async () => (await axios.get<{ enabled: boolean }>('/payment/jazzcash-banner')).data.enabled,
        staleTime: REFRESH_INTERVAL_MS,
        refetchInterval: REFRESH_INTERVAL_MS,
        enabled,
    });

    return { isJazzCashDown: enabled && !isError && data === true, refetch };
};
