import { User } from './schema';

export type EmployeeListStatus =
    | 'active'
    | 'inactive'
    | 'rejected'
    | 'pending_approval'
    | 'awaiting_verification';

export function getEmployeeListStatus(user: User): EmployeeListStatus {
    if (user.rejected_at) {
        return 'rejected';
    }
    if (user.user_type.toUpperCase() === 'EMPLOYEE' && !user.is_verified) {
        if (user.is_active) {
            return 'awaiting_verification';
        }
        return 'pending_approval';
    }
    if (user.is_active && user.is_verified) {
        return 'active';
    }
    return 'inactive';
}

export function showEmployeeApprovalActions(user: User): boolean {
    const status = getEmployeeListStatus(user);
    return status === 'pending_approval' || status === 'awaiting_verification';
}

export const employeeStatusLabel: Record<EmployeeListStatus, string> = {
    active: 'Active',
    inactive: 'Inactive',
    rejected: 'Rejected',
    pending_approval: 'Pending approval',
    awaiting_verification: 'Awaiting verification',
};