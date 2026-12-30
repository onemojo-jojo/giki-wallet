import { TriangleAlert } from 'lucide-react';

export const JazzCashDownBanner = () => (
    <div role="status" className="mb-4 bg-amber-50 border border-amber-200 rounded-2xl p-4 flex items-start gap-3 text-amber-900">
        <TriangleAlert className="w-5 h-5 mt-0.5 shrink-0 text-amber-600" aria-hidden="true" />
        <p className="text-sm">
            <strong className="font-bold">JazzCash is currently down, so top-ups are unavailable.</strong>{' '}
            You can still book tickets if you have enough balance in your wallet.
        </p>
    </div>
);
