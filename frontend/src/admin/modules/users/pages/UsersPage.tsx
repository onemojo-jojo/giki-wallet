import { useState, useEffect } from 'react';
import { Button } from '@/shared/components/ui/button';
import { Plus } from 'lucide-react';
import { UsersTable } from '../components/UsersTable';
import { UserFormModal } from '../components/UserFormModal';
import { User } from '../schema';
import { Input } from '@/shared/components/ui/Input';
import { Select } from '@/shared/components/ui/Select';
import { PageHeader, TableWrapper } from '../../../shared';
import { useUserStore } from '../store';
import { PaginationControl } from '@/admin/shared/components/PaginationControl';

export const UsersPage = () => {
    const {
        users,
        isLoading,
        fetchUsers,
        toggleUserStatus,
        approveUser,
        rejectUser,
        pagination,
        filters,
        setFilters
    } = useUserStore();

    const totalPages = Math.ceil(pagination.totalCount / pagination.pageSize);

    const handlePageChange = (page: number) => {
        fetchUsers(page);
    };

    const [isModalOpen, setIsModalOpen] = useState(false);
    const [editingUser, setEditingUser] = useState<User | undefined>();
    const [searchTerm, setSearchTerm] = useState<string>(filters.search); // Local state for input

    // Debounce search
    useEffect(() => {
        const timer = setTimeout(() => {
            if (searchTerm !== filters.search) {
                setFilters({ search: searchTerm });
            }
        }, 500);
        return () => clearTimeout(timer);
    }, [searchTerm, setFilters, filters.search]);

    useEffect(() => {
        fetchUsers(pagination.page);
    }, [fetchUsers]); // eslint-disable-line react-hooks/exhaustive-deps

    const handleAddUser = () => {
        setEditingUser(undefined);
        setIsModalOpen(true);
    };

    const handleEditUser = (user: User) => {
        setEditingUser(user);
        setIsModalOpen(true);
    };

    const handleDeleteUser = async (id: string) => {
        if (window.confirm('Are you sure you want to delete this user? This action cannot be undone.')) {
            await useUserStore.getState().deleteUser(id);
        }
    };

    const handleRejectUser = async (id: string) => {
        if (window.confirm('Reject this application? The account is deleted and the applicant is told by email.')) {
            await rejectUser(id);
        }
    };

    const handleSubmitUser = async (userData: Partial<User>) => {
        if (editingUser) {
            await useUserStore.getState().updateUser(editingUser.id, userData);
        } else {
            await useUserStore.getState().createUser(userData);
        }
        setIsModalOpen(false);
        setEditingUser(undefined);
    };
    const handleToggleActive = (id: string) => {
        const user = users.find(u => u.id === id);
        if (user) {
            toggleUserStatus(id, user.is_active);
        }
    };

    return (
        <div className="space-y-6">
            <PageHeader
                title="Users Management"
                description="Manage users and their permissions"
                action={
                    <Button onClick={handleAddUser}>
                        <Plus className="w-4 h-4 mr-2" />
                        Add User
                    </Button>
                }
            />

            {/* Filters */}
            <div className="flex flex-col md:flex-row gap-4">
                <div className="flex-1">
                    <Input
                        placeholder="Search by name, email, or phone..."
                        value={searchTerm}
                        onChange={(e) => setSearchTerm(e.target.value)}
                        className="w-full"
                    />
                </div>
                <div className="w-full md:w-48">
                    <Select
                        value={filters.role}
                        onChange={(value) => setFilters({ role: value })}
                        options={[
                            { value: 'all', label: 'All Roles' },
                            { value: 'STUDENT', label: 'Student' },
                            { value: 'EMPLOYEE', label: 'Employee' },
                            { value: 'TRANSPORT_ADMIN', label: 'Admin' },
                        ]}
                        placeholder="Filter by role"
                    />
                </div>
                <div className="w-full md:w-48">
                    <Select
                        value={filters.status}
                        onChange={(value) => setFilters({ status: value })}
                        options={[
                            { value: 'all', label: 'All Status' },
                            { value: 'active', label: 'Active' },
                            { value: 'inactive', label: 'Inactive' },
                        ]}
                        placeholder="Filter by status"
                    />
                </div>
            </div>

            {/* Users Table */}
            <TableWrapper count={pagination.totalCount} itemName="user" isLoading={isLoading}>
                <div className="flex flex-col">
                    <div className="p-4 border-b">
                        <PaginationControl
                            currentPage={pagination.page}
                            totalPages={totalPages}
                            onPageChange={handlePageChange}
                        />
                    </div>
                    <UsersTable
                        users={users}
                        onEdit={handleEditUser}
                        onDelete={handleDeleteUser}
                        onToggleActive={handleToggleActive}
                        onApprove={approveUser}
                        onReject={handleRejectUser}
                    />
                </div>
            </TableWrapper>

            {/* User Form Modal */}
            <UserFormModal
                isOpen={isModalOpen}
                onClose={() => {
                    setIsModalOpen(false);
                    setEditingUser(undefined);
                }}
                onSubmit={handleSubmitUser}
                user={editingUser}
            />
        </div>
    );
};
