import { User } from '../schema';
import { Table, ActionButtons } from '../../../shared';
import { Button } from '@/shared/components/ui/button';
import { CheckCircle2, XCircle } from 'lucide-react';
import {
    employeeStatusLabel,
    getEmployeeListStatus,
    showEmployeeApprovalActions,
} from '../userStatus';

interface UsersTableProps {
    users: User[];
    onEdit: (user: User) => void;
    onDelete: (id: string) => void;
    onToggleActive: (id: string) => void;
    onApprove: (id: string) => void;
    onReject: (id: string) => void;
}

const getRoleBadge = (role: string) => {
    const roleUpper = role.toUpperCase();
    const styles: Record<string, string> = {
        STUDENT: 'bg-blue-50 text-blue-700 ring-1 ring-inset ring-blue-700/10',
        EMPLOYEE: 'bg-purple-50 text-purple-700 ring-1 ring-inset ring-purple-700/10',
        ADMIN: 'bg-indigo-50 text-indigo-700 ring-1 ring-inset ring-indigo-700/10',
        TRANSPORT_ADMIN: 'bg-indigo-50 text-indigo-700 ring-1 ring-inset ring-indigo-700/10',
        FINANCE_ADMIN: 'bg-indigo-50 text-indigo-700 ring-1 ring-inset ring-indigo-700/10',
        SUPER_ADMIN: 'bg-indigo-50 text-indigo-700 ring-1 ring-inset ring-indigo-700/10',
    };

    const labels: Record<string, string> = {
        STUDENT: 'Student',
        EMPLOYEE: 'Employee',
        TRANSPORT_ADMIN: 'Transport Admin',
        FINANCE_ADMIN: 'Finance Admin',
        SUPER_ADMIN: 'Super Admin',
        ADMIN: 'Admin',
    };

    return (
        <span className={`px-2.5 py-0.5 rounded-full text-xs font-medium ${styles[roleUpper] || 'bg-gray-100 text-gray-800'}`}>
            {labels[roleUpper] || role}
        </span>
    );
};

export const UsersTable = ({
    users,
    onEdit,
    onDelete,
    onToggleActive,
    onApprove,
    onReject
}: UsersTableProps) => {
    const headers = [
        { content: 'Name', align: 'left' as const },
        { content: 'Email', align: 'left' as const },
        { content: 'Phone', align: 'left' as const },
        { content: 'Role', align: 'left' as const },
        { content: 'Status', align: 'left' as const },
        { content: 'Actions', align: 'right' as const },
    ];

    const rows = users.map((user) => ({
        key: user.id,
        cells: [
            <span key="name" className="text-sm font-medium text-gray-900">{user.name}</span>,
            <span key="email" className="text-sm text-gray-600">{user.email}</span>,
            <span key="phone" className="text-sm text-gray-600">{user.phone_number || 'N/A'}</span>,
            getRoleBadge(user.user_type),
            (() => {
                const status = getEmployeeListStatus(user);
                const styles: Record<string, string> = {
                    active: 'bg-emerald-50 text-emerald-700 ring-emerald-600/20',
                    inactive: 'bg-gray-50 text-gray-700 ring-gray-600/20',
                    rejected: 'bg-rose-50 text-rose-800 ring-rose-600/20',
                    pending_approval: 'bg-amber-50 text-amber-800 ring-amber-600/20',
                    awaiting_verification: 'bg-sky-50 text-sky-800 ring-sky-600/20',
                };
                return (
                    <span
                        key="status"
                        className={`inline-flex items-center px-2.5 py-0.5 rounded-full text-xs font-medium ring-1 ring-inset ${styles[status]}`}
                    >
                        {employeeStatusLabel[status]}
                    </span>
                );
            })(),
            <div key="actions" className="flex items-center justify-end gap-2">
                {user.user_type === 'EMPLOYEE' && showEmployeeApprovalActions(user) && (
                    <div className="flex items-center border-r pr-2 mr-1 gap-1">
                        <Button
                            variant="ghost"
                            size="icon"
                            className="h-8 w-8 text-green-600 hover:text-green-700 hover:bg-green-50"
                            onClick={() => onApprove(user.id)}
                            title="Approve Employee"
                        >
                            <CheckCircle2 className="w-4 h-4" />
                        </Button>
                        <Button
                            variant="ghost"
                            size="icon"
                            className="h-8 w-8 text-red-600 hover:text-red-700 hover:bg-red-50"
                            onClick={() => onReject(user.id)}
                            title="Reject Employee"
                        >
                            <XCircle className="w-4 h-4" />
                        </Button>
                    </div>
                )}
                <ActionButtons
                    onEdit={() => onEdit(user)}
                    onDelete={() => onDelete(user.id)}
                    onToggle={() => onToggleActive(user.id)}
                    isActive={user.is_active}
                    showToggle={true}
                    activeLabel="Deactivate"
                    inactiveLabel="Activate"
                />
            </div>,
        ],
    }));

    return (
        <Table
            headers={headers}
            rows={rows}
            emptyMessage="No users found. Add your first user to get started."
        />
    );
};

