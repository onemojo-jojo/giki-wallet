import { Component, type ReactNode } from 'react';

// Plain links, because the router or the app's state may be what broke.
export const CrashPage = () => (
    <main role="alert" className="min-h-screen flex flex-col items-center justify-center gap-4 bg-gray-50 px-6 text-center">
        <h1 className="text-2xl font-bold text-gray-900">Something went wrong</h1>
        <p className="max-w-md text-gray-600">
            This page stopped working. If you were paying or booking, it may still have gone through. Check your
            wallet and tickets before you try again.
        </p>
        <div className="flex flex-wrap justify-center gap-3">
            <button
                type="button"
                onClick={() => window.location.reload()}
                className="px-4 py-2 bg-primary text-white rounded-md hover:bg-primary/90 transition-colors"
            >
                Reload page
            </button>
            <a href="/tickets" className="px-4 py-2 border border-gray-300 rounded-md text-gray-700">My tickets</a>
            <a href="/" className="px-4 py-2 border border-gray-300 rounded-md text-gray-700">Home</a>
        </div>
    </main>
);

// Catches errors outside the router, which has its own errorElement.
export class ErrorBoundary extends Component<{ children: ReactNode }, { crashed: boolean }> {
    state = { crashed: false };

    static getDerivedStateFromError() {
        return { crashed: true };
    }

    render() {
        return this.state.crashed ? <CrashPage /> : this.props.children;
    }
}
