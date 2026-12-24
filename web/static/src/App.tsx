import { useState, useEffect, useMemo } from 'react';
import { BrowserRouter, Routes, Route, Navigate } from 'react-router-dom';
import { ConfigProvider, App as AntApp, Spin } from 'antd';
import { useTheme } from './hooks/useTheme';
import { getAppPalette, getThemeConfig } from './theme/tokens';
import { ThemeCssVars } from './theme/ThemeCssVars';
import { MainLayout } from './layouts/MainLayout';
import { Dashboard } from './pages/Dashboard';
import { Jobs } from './pages/Jobs';
import { JobDetail } from './pages/JobDetail';
import { CreateJob } from './pages/CreateJob';
import { QueueJobs } from './pages/QueueJobs';
import { DLQView } from './pages/DLQView';
import { DelayedMessages } from './pages/DelayedMessages';
import { ConfigView } from './pages/ConfigView';
import { Debug } from './pages/Debug';
import { CronJobs } from './pages/CronJobs';
import { Actions } from './pages/Actions';
import { ActionDetail } from './pages/ActionDetail';
import { ActionExecutions } from './pages/ActionExecutions';
import { ActionExecutionDetail } from './pages/ActionExecutionDetail';
import { Login } from './pages/Login';
import { apiClient } from './api/client';
import { routerBasename } from './basePath';

function ProtectedRoute({ children }: { children: React.ReactNode }) {
  const [status, setStatus] = useState<'loading' | 'allowed' | 'denied'>('loading');

  useEffect(() => {
    let cancelled = false;

    apiClient
      .getAuthStatus()
      .then((s) => {
        if (!cancelled) {
          setStatus(!s.enabled || s.authenticated ? 'allowed' : 'denied');
        }
      })
      .catch(() => {
        if (!cancelled) {
          setStatus('denied');
        }
      });

    return () => {
      cancelled = true;
    };
  }, []);

  if (status === 'loading') {
    return (
      <div style={{ minHeight: '100vh', display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
        <Spin size="large" />
      </div>
    );
  }

  if (status === 'denied') {
    return <Navigate to="/login" replace />;
  }

  return <>{children}</>;
}

export default function App() {
  const { mode } = useTheme();

  // The palette goes to both AntD and the CSS variables, so the object must be stable:
  // otherwise the effect would rewrite the variables on every render.
  const palette = useMemo(() => getAppPalette(mode), [mode]);
  const themeConfig = useMemo(() => getThemeConfig(mode), [mode]);

  return (
    <ConfigProvider theme={themeConfig}>
      <ThemeCssVars palette={palette} />
      <AntApp>
        <BrowserRouter basename={routerBasename}>
          <Routes>
            <Route path="/login" element={<Login />} />
            <Route
              path="/"
              element={
                <ProtectedRoute>
                  <MainLayout />
                </ProtectedRoute>
              }
            >
              <Route index element={<Dashboard />} />
              <Route path="jobs" element={<Jobs />} />
              <Route path="jobs/create" element={<CreateJob />} />
              <Route path="jobs/:id" element={<JobDetail />} />
              <Route path="queue" element={<QueueJobs />} />
              <Route path="dlq" element={<DLQView />} />
              <Route path="delayed" element={<DelayedMessages />} />
              <Route path="config" element={<ConfigView />} />
              <Route path="debug" element={<Debug />} />
              <Route path="cronjobs" element={<CronJobs />} />
              <Route path="actions" element={<Actions />} />
              <Route path="actions/:name" element={<ActionDetail />} />
              <Route path="action-executions" element={<ActionExecutions />} />
              <Route path="action-executions/:id" element={<ActionExecutionDetail />} />
            </Route>
            <Route path="*" element={<Navigate to="/" replace />} />
          </Routes>
        </BrowserRouter>
      </AntApp>
    </ConfigProvider>
  );
}