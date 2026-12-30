import { cleanup, render, screen } from '@testing-library/react';
import { createMemoryRouter, RouterProvider } from 'react-router-dom';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { CrashPage, ErrorBoundary } from './CrashPage';

const Broken = () => {
    throw new Error('secret-detail');
};

beforeEach(() => vi.spyOn(console, 'error').mockImplementation(() => {}));
afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
});

function expectCrashPage() {
    expect(screen.getByRole('alert')).toHaveTextContent('Check your wallet and tickets before you try again');
    expect(screen.getByRole('button', { name: 'Reload page' })).toBeInTheDocument();
    expect(document.body.textContent).not.toContain('secret-detail');
}

it('replaces a broken app without showing the error', () => {
    render(<ErrorBoundary><Broken /></ErrorBoundary>);
    expectCrashPage();
});

it('replaces a broken page inside the router', () => {
    const router = createMemoryRouter([{ errorElement: <CrashPage />, children: [{ path: '/', element: <Broken /> }] }]);
    render(<RouterProvider router={router} />);
    expectCrashPage();
});

it('shows the app while nothing is broken', () => {
    render(<ErrorBoundary>fine</ErrorBoundary>);
    expect(screen.getByText('fine')).toBeInTheDocument();
});
