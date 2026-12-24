import { useState, useEffect } from 'react';
import { Table, Button, Input, Select, Dropdown, Modal, Tooltip } from 'antd';
import type { ColumnsType } from 'antd/es/table';
import {
  SearchOutlined,
  DeleteOutlined,
  EyeOutlined,
  PlusOutlined,
  PauseCircleOutlined,
  PlayCircleOutlined,
  MoreOutlined,
} from '@ant-design/icons';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { apiClient } from '../api/client';
import { errorToastText } from '../utils/errors';
import { showErrorToast, showSuccessToast } from '../utils/toast';
import { EmptyState } from '../components/EmptyState';
import { EntityLink } from '../components/EntityLink';
import { PageHeader } from '../components/PageHeader';
import { StateTag } from '../components/StateTag';
import { rowClickProps } from '../components/tableRow';
import { AutoRefreshButton } from '../components/AutoRefreshButton';
import { LastUpdated } from '../components/LastUpdated';
import { useAutoRefresh } from '../hooks/useAutoRefresh';
import { useAutoRefreshInterval } from '../hooks/useAutoRefreshInterval';
import { useAsyncData } from '../hooks/useAsyncData';
import { usePageSize } from '../hooks/usePageSize';
import type { JobResponse } from '../types';

const STATE_OPTIONS = [
  'Pending',
  'Running',
  'Succeeded',
  'Failed',
  'FailedDeadline',
  'FailedInfra',
  'Retrying',
  'Suspended',
].map((value) => ({ value, label: value }));

const TERMINAL_STATES = new Set([
  'Succeeded',
  'Failed',
  'FailedDeadline',
  'FailedInfra',
  'FailedInit',
  'FailedCreate',
  'Deleted',
  'DeletedTTL',
]);

export function Jobs() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const [searchText, setSearchText] = useState('');
  const [actionOptions, setActionOptions] = useState<{ value: string; label: string }[]>([]);
  const [actionFilter, setActionFilter] = useState<string | undefined>(searchParams.get('action') ?? undefined);
  const triggerFilter = searchParams.get('trigger') ?? undefined;
  const [stateFilter, setStateFilter] = useState<string | undefined>(searchParams.get('state') ?? undefined);
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('jobs');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = usePageSize('jobs');

  // Cancelling the previous request and protection from a "late" response live in useAsyncData.
  const jobsQuery = useAsyncData(
    (signal) =>
      apiClient.getJobs(
        { action: actionFilter, state: stateFilter, trigger: triggerFilter, page, page_size: pageSize },
        signal,
      ),
    [actionFilter, stateFilter, triggerFilter, page, pageSize],
    { onError: (err) => showErrorToast(errorToastText('Failed to load jobs', err)) },
  );

  const jobs = jobsQuery.data?.items ?? [];
  const total = jobsQuery.data?.total ?? 0;
  // The table spinner is only for the first load and filter changes; auto-refresh is quiet.
  const loading = jobsQuery.loading;
  const lastUpdated = jobsQuery.updatedAt;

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

  const refresh = useAutoRefresh(jobsQuery.reload, refreshInterval);

  const handleDelete = async (name: string) => {
    try {
      await apiClient.deleteJob(name);
      showSuccessToast(`Job ${name} deleted`);
      jobsQuery.reload();
    } catch (err) {
      showErrorToast(errorToastText('Failed to delete job', err));
    }
  };

  const handleSuspend = async (name: string) => {
    try {
      await apiClient.suspendJob(name);
      showSuccessToast(`Job ${name} suspended`);
      jobsQuery.reload();
    } catch (err) {
      showErrorToast(errorToastText('Failed to suspend job', err));
    }
  };

  const handleResume = async (name: string) => {
    try {
      await apiClient.resumeJob(name);
      showSuccessToast(`Job ${name} resumed`);
      jobsQuery.reload();
    } catch (err) {
      showErrorToast(errorToastText('Failed to resume job', err));
    }
  };

  const filteredJobs = (jobs || []).filter((j) => {
    const name = j.name || '';
    const action = j.action || '';
    return (
      name.toLowerCase().includes(searchText.toLowerCase()) ||
      action.toLowerCase().includes(searchText.toLowerCase())
    );
  });

  const columns: ColumnsType<JobResponse> = [
    {
      title: 'Name',
      dataIndex: 'name',
      key: 'name',
      sorter: (a: JobResponse, b: JobResponse) => a.name.localeCompare(b.name),
      defaultSortOrder: 'ascend',
    },
    {
      title: 'Action',
      dataIndex: 'action',
      key: 'action',
      render: (v: string) => (v ? <EntityLink to={`/actions/${v}`}>{v}</EntityLink> : '-'),
      sorter: (a: JobResponse, b: JobResponse) => a.action.localeCompare(b.action),
    },
    {
      title: 'State',
      dataIndex: 'state',
      key: 'state',
      // The status reason is in the tooltip: for PendingError/FailedCreate this is the only place
      // where "why" is visible (the AE has no outcome at that moment yet)
      render: (state: string, record: JobResponse) =>
        record.reason ? (
          <Tooltip title={record.reason}>
            <span>
              <StateTag state={state} />
            </span>
          </Tooltip>
        ) : (
          <StateTag state={state} />
        ),
    },
    {
      title: 'K8s State',
      dataIndex: 'state_kube',
      key: 'state_kube',
      // The raw k8s value is text, not a chip: it is a status (statuses are "dot + word", chips only for
      // categorical values). A neutral chip on the header cell/hover row of the light theme merged with the background.
      render: (state: string) => state || '-',
    },
    {
      title: 'Pods',
      dataIndex: 'parallelism',
      key: 'parallelism',
      // parallelism — how many pods the Job holds: > 1 for fan-out, 1 for single-pod (may be absent)
      render: (v?: number) => v ?? 1,
      sorter: (a: JobResponse, b: JobResponse) => (a.parallelism ?? 1) - (b.parallelism ?? 1),
    },
    {
      title: 'Started At',
      dataIndex: 'started_at',
      key: 'started_at',
      // started_at may be absent (the Job has not started yet) — hence "-" and a safe comparator
      // without new Date(undefined) → NaN, which breaks sorting.
      render: (v?: string) => (v ? new Date(v).toLocaleString() : '-'),
      sorter: (a: JobResponse, b: JobResponse) =>
        (a.started_at ? new Date(a.started_at).getTime() : 0) -
        (b.started_at ? new Date(b.started_at).getTime() : 0),
    },
    {
      // Not "Actions": the Action column next to it is the Action name from the CRD — headings must not read as one and the same
      title: 'Manage',
      key: 'actions',
      render: (_: unknown, record: JobResponse) => (
        <Dropdown
          trigger={['click']}
          menu={{
            items: [
              { key: 'view', icon: <EyeOutlined />, label: 'View' },
              ...(TERMINAL_STATES.has(record.state)
                ? []
                : [
                    record.suspend
                      ? { key: 'resume', icon: <PlayCircleOutlined />, label: 'Resume' }
                      : { key: 'suspend', icon: <PauseCircleOutlined />, label: 'Suspend' },
                  ]),
              { key: 'delete', icon: <DeleteOutlined />, label: 'Delete', danger: true },
            ],
            onClick: ({ key, domEvent }) => {
              // the menu renders inside the row (antd getPopupContainer → parentNode),
              // a click on an item would bubble up to <tr> and navigate to the Job card.
              domEvent.stopPropagation();

              if (key === 'view') {
                navigate(`/jobs/${record.id ?? record.name}`);
              } else if (key === 'suspend') {
                handleSuspend(record.name);
              } else if (key === 'resume') {
                handleResume(record.name);
              } else if (key === 'delete') {
                Modal.confirm({
                  title: 'Delete job',
                  content: `Are you sure you want to delete ${record.name}?`,
                  okText: 'Yes',
                  cancelText: 'No',
                  okButtonProps: { danger: true },
                  onOk: () => handleDelete(record.name),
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
        title="Jobs"
        extra={[
          <LastUpdated key="updated" value={lastUpdated} />,
          <Input
            key="search"
            placeholder="Search jobs..."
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
            loading={jobsQuery.fetching}
          />,
          <Button key="create" type="primary" icon={<PlusOutlined />} onClick={() => navigate('/jobs/create')}>
            Create Job
          </Button>,
        ]}
      />

      <Table
        dataSource={filteredJobs}
        columns={columns}
        rowKey={(record) => record.id ?? record.name ?? JSON.stringify(record)}
        // The row leads to the detail screen; from the keyboard the link in the Name column does that.
        onRow={(record) =>
          rowClickProps(record.id ?? record.name ? `/jobs/${record.id ?? record.name}` : undefined, navigate)
        }
        loading={loading}
        locale={{
          emptyText: (
            <EmptyState
              title="No jobs match these filters"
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