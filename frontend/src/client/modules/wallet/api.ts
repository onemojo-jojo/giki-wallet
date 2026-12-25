import { apiClient } from '@/lib/axios';
import { z } from 'zod';
import {
    topUpRequestSchema,
    topUpResultSchema,
    balanceSchema,
    historyResponseSchema
} from './validators';
import { TopUpRequest } from './types';

// Infer types from schemas
export type BalanceResponse = z.infer<typeof balanceSchema>;
export type ApiTransaction = z.infer<typeof historyResponseSchema>[number];
// Re-export TopUp result type
export type TopUpResult = z.infer<typeof topUpResultSchema>;

export async function getBalance() {
    const res = await apiClient.get<BalanceResponse>('/wallet/balance');
    return balanceSchema.parse(res.data);
}

export async function getHistory() {
    const res = await apiClient.get<ApiTransaction[]>('/wallet/history');
    return historyResponseSchema.parse(res.data);
}

// Longer than the backend's JazzCash submit and follow-up inquiry, 45 seconds each.
const TOP_UP_TIMEOUT_MS = 95_000;

export async function topUp(request: TopUpRequest & { timeout?: number }, signal?: AbortSignal) {
    const { timeout, ...data } = request;

    // Validate request
    topUpRequestSchema.parse(data);

    const res = await apiClient.post<TopUpResult>('/payment/topup', data, {
        timeout: timeout || TOP_UP_TIMEOUT_MS,
        signal
    });

    // Validate and return response
    return topUpResultSchema.parse(res.data);
}

// Read-only: finds a top-up whose first response was lost, and never submits a payment.
export async function getTransactionStatusByKey(idempotencyKey: string) {
    const res = await apiClient.get<TopUpResult>(`/payment/status/key/${idempotencyKey}`);
    return topUpResultSchema.parse(res.data);
}

export async function getTransactionStatus(txnRefNo: string, signal?: AbortSignal) {
    const res = await apiClient.get<TopUpResult>(`/payment/status/${txnRefNo}`, { signal });
    return topUpResultSchema.parse(res.data);
}
