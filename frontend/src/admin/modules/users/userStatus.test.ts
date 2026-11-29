import { describe, expect, it } from 'vitest';
import {
    employeeStatusLabel,
    getEmployeeListStatus,
    showEmployeeApprovalActions,
} from './userStatus';
import { User } from './schema';

const baseUser: User = {
    id: '00000000-0000-4000-8000-000000000001',
    name: 'Test User',
    email: 'test@giki.edu.pk',
    phone_number: '03000000000',
    is_active: false,
    is_verified: false,
    user_type: 'EMPLOYEE',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
};

describe('getEmployeeListStatus', () => {
    it('returns rejected when rejected_at is set', () => {
        const user = { ...baseUser, rejected_at: '2026-01-02T00:00:00Z' };
        expect(getEmployeeListStatus(user)).toBe('rejected');
        expect(employeeStatusLabel.rejected).toBe('Rejected');
    });

    it('returns pending_approval for inactive unverified employee', () => {
        expect(getEmployeeListStatus(baseUser)).toBe('pending_approval');
    });

    it('returns awaiting_verification when approved but unverified', () => {
        const user = { ...baseUser, is_active: true };
        expect(getEmployeeListStatus(user)).toBe('awaiting_verification');
    });

    it('hides approval actions for rejected and active users', () => {
        expect(showEmployeeApprovalActions(baseUser)).toBe(true);
        expect(
            showEmployeeApprovalActions({ ...baseUser, rejected_at: '2026-01-02T00:00:00Z' })
        ).toBe(false);
        expect(
            showEmployeeApprovalActions({ ...baseUser, is_active: true, is_verified: true })
        ).toBe(false);
    });
});