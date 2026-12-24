import { Card, Spin, Tabs } from 'antd';
import { apiClient } from '../api/client';
import { CodeBlock } from '../components/CodeBlock';
import { PageHeader } from '../components/PageHeader';
import { useAsyncData } from '../hooks/useAsyncData';

export function Debug() {
  // Both fetches are one aggregate request: they are cancelled together when leaving the page.
  const debugQuery = useAsyncData(
    (signal) =>
      Promise.all([
        apiClient.getDebugLimiter(signal),
        apiClient.getDebugKubernetes(signal),
        apiClient.getStatuses(signal),
      ]),
    [],
  );

  const limiter = debugQuery.data?.[0] ?? null;
  const kubernetes = debugQuery.data?.[1] ?? null;
  const statuses = debugQuery.data?.[2] ?? null;
  const loading = debugQuery.loading;

  if (loading) {
    return (
      <div style={{ textAlign: 'center', padding: 100 }}>
        <Spin size="large" />
      </div>
    );
  }

  return (
    <div>
      <PageHeader title="Debug Information" />
      <Tabs
        items={[
          {
            key: 'limiter',
            label: 'Rate Limiter',
            children: (
              <Card>
                <CodeBlock value={limiter || 'No data'} maxHeight={560} caption="GET /api/v1/debug/limiter" />
              </Card>
            ),
          },
          {
            key: 'kubernetes',
            label: 'Kubernetes State',
            children: (
              <Card>
                <CodeBlock
                  value={kubernetes || 'No data'}
                  maxHeight={560}
                  caption="GET /api/v1/debug/kubernetes"
                />
              </Card>
            ),
          },
          {
            key: 'statuses',
            label: 'Statuses',
            children: (
              <Card>
                <CodeBlock value={statuses || 'No data'} maxHeight={560} caption="GET /statuses" />
              </Card>
            ),
          },
        ]}
      />
    </div>
  );
}