import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router-dom';
import { QueryClientProvider } from '@tanstack/react-query';
import { queryClient } from './lib/query-client';
import './index.css';
import App from './App.tsx';
import { reportCrash, startReporting } from './lib/report';
import { ErrorBoundary } from './shared/components/CrashPage';

startReporting();

createRoot(document.getElementById('root')!, {
    onCaughtError: reportCrash,
    onUncaughtError: reportCrash,
}).render(
    <StrictMode>
        <QueryClientProvider client={queryClient}>
            <ErrorBoundary>
                <App />
            </ErrorBoundary>
        </QueryClientProvider>
    </StrictMode>,
);
