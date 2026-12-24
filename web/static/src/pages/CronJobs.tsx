import { useState, useEffect } from 'react';
import { Table, Input, Select, Button, Dropdown, Modal, theme as antdTheme } from 'antd';
import type { ColumnsType } from 'antd/es/table';
import { useNavigate, useSearchParams } from 'react-router-dom';
import {
  AppstoreOutlined,
  PlayCircleOutlined,
  SearchOutlined,
  MoreOutlined,
} from '@ant-design/icons';
import { apiClient } from '../api/client';
import { errorToastText } from '../utils/errors';
import { showErrorToast, showSuccessToast } from '../utils/toast';
import { EmptyState } from '../components/EmptyState';
import { EntityLink } from '../components/EntityLink';
import { PageHeader } from '../components/PageHeader';
import { StateTag } from '../components/StateTag';
import { AutoRefreshButton } from '../components/AutoRefreshButton';
import { LastUpdated } from '../components/LastUpdated';
import { useAutoRefresh } from '../hooks/useAutoRefresh';
import { useAutoRefreshInterval } from '../hooks/useAutoRefreshInterval';
import { useAsyncData } from '../hooks/useAsyncData';
import { usePageSize } from '../hooks/usePageSize';
import type { CronJobResponse } from '../types';

const STATE_OPTIONS = [
  'Active',
  'Suspended',
].map((value) => ({ value, label: value }));

export function CronJobs() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const [searchText, setSearchText] = useState('');
  const [actionOptions, setActionOptions] = useState<{ value: string; label: string }[]>([]);
  const [actionFilter, setActionFilter] = useState<string | undefined>(searchParams.get('action') ?? undefined);
  const [stateFilter, setStateFilter] = useState<string | undefined>(undefined);
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('cronjobs');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = usePageSize('cronjobs');
  const { token } = antdTheme.useToken();

  // Cancelling the previous request and protection from a "late" response live in useAsyncData.
  const cronJobsQuery = useAsyncData(
    (signal) => apiClient.getCronJobs({ action: actionFilter, state: stateFilter, page, page_size: pageSize }, signal),
    [actionFilter, stateFilter, page, pageSize],
  );

  const cronJobs = cronJobsQuery.data?.items ?? [];
  const total = cronJobsQuery.data?.total ?? 0;
  const loading = cronJobsQuery.loading;
  const lastUpdated = cronJobsQuery.updatedAt;

  useEffect(() => {
    apiClient
      .getActions({ page_size: 100 })
      .then((data) => {
        setActionOptions((data?.items ?? []).map((a) => ({ value: a.name, label: a.name })));
      })
      .catch(() => {
        // keep empty options on failure
      });
  }, []);

  const refresh = useAutoRefresh(cronJobsQuery.reload, refreshInterval);

  const handleRun = async (name: string) => {
    try {
      const result = await apiClient.runCronJob(name);

      showSuccessToast(
        <span>
          CronJob {name} triggered.{' '}
          <a onClick={() => navigate(`/jobs?action=${result.type}&trigger=schedule,manual`)}>View runs</a>
        </span>,
      );

      cronJobsQuery.reload();
    } catch (err) {
      showErrorToast(errorToastText('Failed to run CronJob', err));
    }
  };

  const filtered = (cronJobs || []).filter((c) => {
    const name = c.name || '';
    const action = c.action || '';
    return (
      name.toLowerCase().includes(searchText.toLowerCase()) ||
      action.toLowerCase().includes(searchText.toLowerCase())
    );
  });

  const columns: ColumnsType<CronJobResponse> = [
    {
      title: 'Name',
      dataIndex: 'name',
      key: 'name',
      render: (name: string | undefined) => name || '-',
      sorter: (a, b) => (a.name || '').localeCompare(b.name || ''),
      defaultSortOrder: 'ascend',
    },
    {
      title: 'Action',
      dataIndex: 'action',
      key: 'action',
      render: (action: string | undefined) => (action ? <EntityLink to={`/actions/${action}`}>{action}</EntityLink> : '-'),
      sorter: (a, b) => (a.action || '').localeCompare(b.action || ''),
    },
    {
      title: 'Schedule',
      dataIndex: 'schedule',
      key: 'schedule',
      render: (schedule: string) => (
        <code style={{ background: token.colorFillTertiary, padding: '2px 6px', borderRadius: token.borderRadiusSM }}>
          {schedule || '-'}
        </code>
      ),
    },
    {
      title: 'State',
      dataIndex: 'state',
      key: 'state',
      render: (state: string) => <StateTag state={state} />,
    },
    {
      title: 'Last Schedule Time',
      dataIndex: 'last_schedule_time',
      key: 'last_schedule_time',
      // last_schedule_time is absent until the CronJob has run on schedule.
      render: (v?: string) => (v ? new Date(v).toLocaleString() : '-'),
      sorter: (a, b) => {
        const ta = a.last_schedule_time ? new Date(a.last_schedule_time).getTime() : 0;
        const tb = b.last_schedule_time ? new Date(b.last_schedule_time).getTime() : 0;
        return ta - tb;
      },
    },
    {
      // Not "Actions": the Action column next to it is the Action name from the CRD — headings must not read as one and the same
      title: 'Manage',
      key: 'actions',
      render: (_: unknown, record: CronJobResponse) => (
        <Dropdown
          trigger={['click']}
          menu={{
            items: [
              ...(record.action
                ? [{ key: 'view-jobs', icon: <AppstoreOutlined />, label: 'View Jobs' }]
                : []),
              { key: 'run', icon: <PlayCircleOutlined />, label: 'Run' },
            ],
            onClick: ({ key, domEvent }) => {
              // the menu renders inside the row (antd getPopupContainer → parentNode),
              // a click on an item would bubble up to <tr> and navigate to the card.
              domEvent.stopPropagation();

              if (key === 'view-jobs') {
                navigate(`/jobs?action=${record.action}&trigger=schedule,manual`);
              } else if (key === 'run') {
                Modal.confirm({
                  title: 'Run CronJob',
                  content: `Are you sure you want to run ${record.name}?`,
                  okText: 'Yes',
                  cancelText: 'No',
                  onOk: () => handleRun(record.name),
                });
              }
            },
          }}
        >
          <Button type="text" size="small" icon={<MoreOutlined />} aria-label="Actions" className="rowact" />
        </Dropdown>
      ),
    },
  ];

  return (
    <div>
      <PageHeader
        title="CronJobs"
        extra={[
          <LastUpdated key="updated" value={lastUpdated} />,
          <Input
            key="search"
            placeholder="Search cronjobs..."
            prefix={<SearchOutlined />}
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
            style={{ width: 200 }}
            allowClear
          />,
          <Select
            key="action"
            allowClear
            showSearch
            placeholder="Action"
            style={{ width: 200 }}
            value={actionFilter}
            onChange={(value) => {
              setPage(1);
              setActionFilter(value);
            }}
            options={actionOptions}
          />,
          <Select
            key="state"
            allowClear
            placeholder="State"
            style={{ width: 150 }}
            value={stateFilter}
            onChange={(value) => {
              setPage(1);
              setStateFilter(value);
            }}
            options={STATE_OPTIONS}
          />,
          <AutoRefreshButton
            key="refresh"
            value={refreshInterval}
            onChange={setRefreshInterval}
            onRefresh={refresh}
            loading={cronJobsQuery.fetching}
          />,
        ]}
      />

      <Table
        dataSource={filtered}
        columns={columns}
        rowKey={(record) => record.name || JSON.stringify(record)}
        loading={loading}
        locale={{
          emptyText: (
            <EmptyState
              title="No cronjobs match these filters"
              description="Change the search text, action or state."
              action={
                <Button
                  size="small"
                  onClick={() => {
                    setSearchText('');
                    setActionFilter(undefined);
                    setStateFilter(undefined);
                    setPage(1);
                  }}
                >
                  Reset filters
                </Button>
              }
            />
          ),
        }}
        pagination={{
          current: page,
          pageSize,
          total,
          showSizeChanger: true,
          pageSizeOptions: ['10', '20', '50', '100'],
          showTotal: (t) => `Total ${t} records`,
          onChange: (nextPage, nextPageSize) => {
            if (nextPageSize !== pageSize) {
              setPageSize(nextPageSize);
              setPage(1);
            } else {
              setPage(nextPage);
            }
          },
        }}
      />
    </div>
  );
}