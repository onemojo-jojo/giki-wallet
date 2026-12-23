import { useQuery } from '@tanstack/react-query';
import { TriangleAlert } from 'lucide-react';
import axios from '@/lib/axios';

const REFRESH_INTERVAL_MS = 60_000;

// Admins switch this on and off from the Settings page. It is hidden whenever the latest status check failed.
export const JazzCashDownBanner = () => {
    const { data: enabled, isError } = useQuery({
        queryKey: ['jazzcash-banner'],
        queryFn: async () => (await axios.get<{ enabled: boolean }>('/payment/jazzcash-banner')).data.enabled,
        staleTime: REFRESH_INTERVAL_MS,
        refetchInterval: REFRESH_INTERVAL_MS,
    });

    if (isError || enabled !== true) return null;

    return (
        <div role="status" className="mb-4 bg-amber-50 border border-amber-200 rounded-2xl p-4 flex items-start gap-3 text-amber-900">
            <TriangleAlert className="w-5 h-5 mt-0.5 shrink-0 text-amber-600" aria-hidden="true" />
            <p className="text-sm">
                <strong className="font-bold">JazzCash is currently down.</strong>{' '}
                Wallet top-ups, including card payments, may not work right now. You can still book using your existing balance.
            </p>
        </div>
    );
};
