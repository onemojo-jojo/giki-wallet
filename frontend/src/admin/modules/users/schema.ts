import { z } from 'zod';

export const userRoleSchema = z.enum(['STUDENT', 'EMPLOYEE', 'TRANSPORT_ADMIN']);

export const userSchema = z.object({
    id: z.string().uuid(),
    name: z.string().min(2, 'Name must be at least 2 characters'),
    email: z.string().email('Invalid email address'),
    phone_number: z.string().optional().nullable(),
    is_active: z.boolean(),
    is_verified: z.boolean(),
    rejected_at: z.string().nullable().optional(),
    user_type: z.string(),
    created_at: z.string(),
    updated_at: z.string(),
});

export const updateUserStatusSchema = z.object({
    is_active: z.boolean(),
});

export type User = z.infer<typeof userSchema>;
export type UserRole = z.infer<typeof userRoleSchema>;
export type UpdateUserStatus = z.infer<typeof updateUserStatusSchema>;

export interface RejectEmployeeResponse {
    user?: User;
    account_deleted: boolean;
    account_retained: boolean;
    account_deletion_failed?: boolean;
    deletion_error_code?: string;
    rejection_committed?: boolean;
    notification_status?:
        | 'enqueued'
        | 'already_queued'
        | 'already_delivered'
        | 'enqueue_failed'
        | 'delivery_failed';
    already_rejected: boolean;
}

export interface UsersPaginationResponse {
    data: User[];
    total_count: number;
    page: number;
    page_size: number;
}

