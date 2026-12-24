import { useState, useEffect, useMemo } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { Table, Tag, Button, Input, Select, Dropdown } from 'antd';
import type { ColumnsType } from 'antd/es/table';
import {
  SearchOutlined,
  EyeOutlined,
  MoreOutlined,
} from '@ant-design/icons';
import { apiClient } from '../api/client';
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
import type { ActionExecutionResponse } from '../types';

// `status.state` values from the CRD (`ExecutionState`) are an **outcome**, not a Job phase:
// `InProgress` (no result yet), `Succeeded`, `Failed`, `FailedDeadline`,
// `FailedInfra` (infra failure: the Job was not created / the pod did not start), `Unknown`
// (no result will come: the Job disappeared). The live Job state is the Job API and the Jobs page.
export const STATE_OPTIONS = [
  'Succeeded',
  'Failed',
  'FailedDeadline',
  'FailedInfra',
  'InProgress',
  'Unknown',
].map((value) => ({ value, label: value }));

// The "failed deliveries" filter: helps find what can be retried with a replay
const DELIVERY_OPTIONS = [
  { value: 'failed', label: 'Delivery: Failed' },
];

export function ActionExecutions() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const [searchText, setSearchText] = useState('');
  const [actionOptions, setActionOptions] = useState<{ value: string; label: string }[]>([]);
  const [actionFilter, setActionFilter] = useState<string | undefined>(searchParams.get('action') ?? undefined);
  const [jobFilter, setJobFilter] = useState<string | undefined>(searchParams.get('id') ?? undefined);
  const [stateFilter, setStateFilter] = useState<string | undefined>(undefined);
  const [deliveryFilter, setDeliveryFilter] = useState<string | undefined>(undefined);
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('action-executions');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = usePageSize('action-executions');

  // Cancelling the previous request and protection from a "late" response live in useAsyncData.
  const executionsQuery = useAsyncData(
    (signal) =>
      apiClient.getActionExecutions(
        { action: actionFilter, state: stateFilter, delivery: deliveryFilter, id: jobFilter, page, page_size: pageSize },
        signal,
      ),
    [actionFilter, jobFilter, stateFilter, deliveryFilter, page, pageSize],
  );

  const executions = executionsQuery.data?.items ?? [];
  const total = executionsQuery.data?.total ?? 0;
  const loading = executionsQuery.loading;
  const lastUpdated = executionsQuery.updatedAt;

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

  const refresh = useAutoRefresh(executionsQuery.reload, refreshInterval);

  const filtered = (executions || []).filter((e) => {
    const name = e.name || '';
    const action = e.action || '';
    return (
      name.toLowerCase().includes(searchText.toLowerCase()) ||
      action.toLowerCase().includes(searchText.toLowerCase())
    );
  });

  // Action filter options: the history list (comes from the backend and also knows Actions
  // removed from the CRD Action) + the CRD list + names met in the records + the current filter
  // value. The CRD list alone would not bring deleted ones back, so without history there would
  // be nothing to filter them by.
  const actionFilterOptions = useMemo(() => {
    const names = new Set<string>();

    actionOptions.forEach((o) => names.add(o.value));
    (executionsQuery.data?.actions ?? []).forEach((a) => names.add(a));
    executions.forEach((e) => {
      if (e.action) names.add(e.action);
    });
    if (actionFilter) names.add(actionFilter);

    return [...names].sort((a, b) => a.localeCompare(b)).map((value) => ({ value, label: value }));
  }, [actionOptions, executionsQuery.data?.actions, executions, actionFilter]);

  const columns: ColumnsType<ActionExecutionResponse> = [
    {
      title: 'Name',
      dataIndex: 'name',
      key: 'name',
      // The link is the keyboard path to the detail screen (a row click is only a mouse convenience).
      render: (name: string | undefined) =>
        name ? (
          <EntityLink entity to={`/action-executions/${name}`}>
            {name}
          </EntityLink>
        ) : (
          '-'
        ),
      sorter: (a, b) => (a.name || '').localeCompare(b.name || ''),
      defaultSortOrder: 'ascend',
    },
    {
      title: 'Action',
      dataIndex: 'action',
      key: 'action',
      render: (v: string | undefined) => (v ? <EntityLink to={`/actions/${v}`}>{v}</EntityLink> : '-'),
    },
    {
      title: 'Created At',
      dataIndex: 'created_at',
      key: 'created_at',
      // created_at may be missing (older backend): a dash and a safe comparator without NaN.
      render: (v?: string) => (v ? new Date(v).toLocaleString() : '-'),
      sorter: (a, b) =>
        (a.created_at ? new Date(a.created_at).getTime() : 0) -
        (b.created_at ? new Date(b.created_at).getTime() : 0),
    },
    {
      title: 'State',
      dataIndex: 'state',
      key: 'state',
      render: (s: string) => <StateTag state={s} />,
    },
    {
      title: 'Attempts',
      dataIndex: 'attempts',
      key: 'attempts',
      render: (v: number | undefined) => v ?? '-',
    },
    {
      title: 'Delivery',
      dataIndex: ['delivery', 'state'],
      key: 'delivery',
      render: (v: string | undefined) => v || '-',
    },
    {
      // Not "Actions": the Action column next to it is the Action name from the CRD — headings must not read as one and the same
      title: 'Manage',
      key: 'actions',
      render: (_: unknown, record: ActionExecutionResponse) => (
        <Dropdown
          trigger={['click']}
          menu={{
            items: [{ key: 'view', icon: <EyeOutlined />, label: 'View' }],
            onClick: ({ key, domEvent }) => {
              // the menu renders inside the row (antd getPopupContainer → parentNode),
              // a click on an item would bubble up to <tr> and navigate to the card.
              domEvent.stopPropagation();

              if (key === 'view') navigate(`/action-executions/${record.name}`);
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
        title="Action Executions"
        extra={[
          // The order is the same on all pages: load time → filters → auto-refresh.
          <LastUpdated key="updated" value={lastUpdated} />,
          jobFilter && (
            <Tag
              key="job"
              closable
              color="blue"
              onClose={() => {
                setPage(1);
                setJobFilter(undefined);
              }}
            >
              Job: {jobFilter}
            </Tag>
          ),
          <Input
            key="search"
            placeholder="Search..."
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
            options={actionFilterOptions}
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
          <Select
            key="delivery"
            allowClear
            placeholder="Delivery"
            style={{ width: 170 }}
            value={deliveryFilter}
            onChange={(value) => {
              setPage(1);
              setDeliveryFilter(value);
            }}
            options={DELIVERY_OPTIONS}
          />,
          <AutoRefreshButton
            key="refresh"
            value={refreshInterval}
            onChange={setRefreshInterval}
            onRefresh={refresh}
            loading={executionsQuery.fetching}
          />,
        ]}
      />

      <Table
        dataSource={filtered}
        columns={columns}
        rowKey={(r) => r.name || JSON.stringify(r)}
        // The row leads to the detail screen; from the keyboard the link in the Name column does that.
        onRow={(record) =>
          rowClickProps(record.name ? `/action-executions/${record.name}` : undefined, navigate)
        }
        loading={loading}
        locale={{
          emptyText: (
            <EmptyState
              title="No executions match these filters"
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