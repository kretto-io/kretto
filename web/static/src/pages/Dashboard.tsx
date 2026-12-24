import { Card, Col, Row, Spin, Table } from 'antd';
import { useNavigate } from 'react-router-dom';
import { apiClient } from '../api/client';
import { AutoRefreshButton } from '../components/AutoRefreshButton';
import { EntityLink } from '../components/EntityLink';
import { EmptyState } from '../components/EmptyState';
import { LastUpdated } from '../components/LastUpdated';
import { MetricCard } from '../components/MetricCard';
import { PageHeader } from '../components/PageHeader';
import { StateTag } from '../components/StateTag';
import { rowClickProps } from '../components/tableRow';
import { useAsyncData } from '../hooks/useAsyncData';
import { useAutoRefresh } from '../hooks/useAutoRefresh';
import { useAutoRefreshInterval } from '../hooks/useAutoRefreshInterval';
import type { JobResponse } from '../types';

export function Dashboard() {
  const navigate = useNavigate();
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('dashboard');

  // Dashboard errors are not shown as a toast (as before): the cards stay
  // with the last data. Auto-refresh is "quiet" (no full-page spinner).
  const jobsQuery = useAsyncData(
    (signal) => apiClient.getJobs({ page: 1, page_size: 100 }, signal),
    [],
  );

  const jobs = jobsQuery.data?.items ?? [];
  const jobsTotal = jobsQuery.data?.total ?? 0;
  const loading = jobsQuery.loading;
  const lastUpdated = jobsQuery.updatedAt;
  const refresh = useAutoRefresh(jobsQuery.reload, refreshInterval);

  if (loading) {
    return (
      <div style={{ textAlign: 'center', padding: 100 }}>
        <Spin size="large" />
      </div>
    );
  }

  const totalJobs = jobsTotal;
  const runningJobs = jobs.filter((j) => j.state === 'Running').length;
  const failedJobs = jobs.filter((j) => j.state === 'Failed').length;
  const completedJobs = jobs.filter((j) => j.state === 'Succeeded').length;

  // started_at may be absent (the Job is created but has not started yet): such ones go last,
  // and without new Date(undefined) → NaN in the comparator (otherwise sorting "sticks").
  const recentJobs = [...jobs]
    .sort(
      (a, b) =>
        (b.started_at ? new Date(b.started_at).getTime() : 0) -
        (a.started_at ? new Date(a.started_at).getTime() : 0),
    )
    .slice(0, 5);

  const columns = [
    {
      title: 'Name',
      dataIndex: 'name',
      key: 'name',
      render: (name: string, record: JobResponse) => (
        <EntityLink entity to={`/jobs/${record.id ?? name}`}>
          {name}
        </EntityLink>
      ),
    },
    {
      title: 'Action',
      dataIndex: 'action',
      key: 'action',
    },
    {
      title: 'State',
      dataIndex: 'state',
      key: 'state',
      render: (state: string) => <StateTag state={state} />,
    },
    {
      title: 'Started At',
      dataIndex: 'started_at',
      key: 'started_at',
      render: (v?: string) => v ? new Date(v).toLocaleString() : '-',
    },
  ];

  return (
    <div>
      <PageHeader
        title="Dashboard"
        extra={[
          <LastUpdated key="updated" value={lastUpdated} />,
          <AutoRefreshButton
            key="refresh"
            value={refreshInterval}
            onChange={setRefreshInterval}
            onRefresh={refresh}
          />,
        ]}
      />

      {/* KPI — MetricCard: role dot + label, neutral value. */}
      <Row gutter={[16, 16]} style={{ marginBottom: 24 }}>
        <Col xs={24} sm={12} lg={6}>
          <MetricCard label="Total Jobs" value={totalJobs} labelHref="/jobs" />
        </Col>
        <Col xs={24} sm={12} lg={6}>
          <MetricCard label="Running" value={runningJobs} tone="run" labelHref="/jobs?state=Running" />
        </Col>
        <Col xs={24} sm={12} lg={6}>
          <MetricCard label="Completed" value={completedJobs} tone="ok" labelHref="/jobs?state=Succeeded" />
        </Col>
        <Col xs={24} sm={12} lg={6}>
          <MetricCard label="Failed" value={failedJobs} tone="err" labelHref="/jobs?state=Failed" />
        </Col>
      </Row>

      <Card title="Recent Jobs">
        <Table
          dataSource={recentJobs}
          columns={columns}
          rowKey="name"
          locale={{
            emptyText: (
              <EmptyState
                title="No jobs yet"
                description="The newest jobs appear here as soon as the first one is created."
              />
            ),
          }}
          pagination={false}
          // A row click is a mouse convenience; from the keyboard the Job is opened by the link in the Name column.
          onRow={(record: JobResponse) => rowClickProps(`/jobs/${record.id ?? record.name}`, navigate)}
        />
      </Card>
    </div>
  );
}