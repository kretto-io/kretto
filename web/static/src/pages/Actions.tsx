import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Table, Tag, Button, Input, Select, Dropdown } from 'antd';
import type { ColumnsType } from 'antd/es/table';
import { SearchOutlined, EyeOutlined, MoreOutlined } from '@ant-design/icons';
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
import type { ActionResponse } from '../types';

export function Actions() {
  const navigate = useNavigate();
  const [searchText, setSearchText] = useState('');
  const [enabledFilter, setEnabledFilter] = useState<boolean | undefined>(undefined);
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('actions');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = usePageSize('actions');

  // Cancelling the previous request and protection from a "late" response live in useAsyncData.
  const actionsQuery = useAsyncData(
    (signal) => apiClient.getActions({ enabled: enabledFilter, page, page_size: pageSize }, signal),
    [enabledFilter, page, pageSize],
  );

  const actions = actionsQuery.data?.items ?? [];
  const total = actionsQuery.data?.total ?? 0;
  const loading = actionsQuery.loading;
  const lastUpdated = actionsQuery.updatedAt;

  const refresh = useAutoRefresh(actionsQuery.reload, refreshInterval);

  const filtered = (actions || []).filter((a) => {
    const name = a.name || '';
    return name.toLowerCase().includes(searchText.toLowerCase());
  });

  const columns: ColumnsType<ActionResponse> = [
    {
      title: 'Name',
      dataIndex: 'name',
      key: 'name',
      render: (name: string | undefined) =>
        name ? (
          <EntityLink entity to={`/actions/${name}`}>
            {name}
          </EntityLink>
        ) : (
          '-'
        ),
      sorter: (a, b) => (a.name || '').localeCompare(b.name || ''),
      defaultSortOrder: 'ascend',
    },
    {
      title: 'Enabled',
      dataIndex: ['spec', 'params', 'enabled'],
      key: 'enabled',
      // The status is "dot + word": the chip `Tag color="success"` in the light theme gives
      // 2.64:1 (text #2f7d32 on the generated colorSuccessBg #b3bdb1) — green on green.
      render: (enabled: boolean | undefined) => (
        <StateTag state={enabled ? 'Enabled' : 'Disabled'} />
      ),
    },
    {
      title: 'Limit',
      dataIndex: ['spec', 'params', 'limit'],
      key: 'limit',
      sorter: (a, b) => (a.spec.params?.limit ?? 0) - (b.spec.params?.limit ?? 0),
    },
    {
      title: 'Manual Run',
      dataIndex: ['spec', 'params', 'manualRun'],
      key: 'manualRun',
      // A categorical value: the chip is neutral, with no colour semantics —
      // colour in the table stays a status sign.
      render: (manual: boolean | undefined) => <Tag>{manual ? 'Manual' : 'Auto'}</Tag>,
    },
    {
      title: 'Schedule',
      dataIndex: ['spec', 'cron', 'schedule'],
      key: 'schedule',
      render: (schedule: string | undefined) =>
        schedule ? <code style={{ padding: '2px 6px' }}>{schedule}</code> : '-',
    },
    {
      title: 'Image',
      dataIndex: ['spec', 'spec', 'container', 'image'],
      key: 'image',
      render: (image: string | undefined) => image || '-',
    },
    {
      // Not "Actions": the section and the entity are Actions/Action — the row management column must not be called that
      title: 'Manage',
      key: 'actions',
      render: (_: unknown, record: ActionResponse) => (
        <Dropdown
          trigger={['click']}
          menu={{
            items: [{ key: 'view', icon: <EyeOutlined />, label: 'View' }],
            onClick: ({ key, domEvent }) => {
              // the menu renders inside the row (antd getPopupContainer → parentNode),
              // a click on an item would bubble up to <tr> and navigate to the card.
              domEvent.stopPropagation();

              if (key === 'view') navigate(`/actions/${record.name}`);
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
        title="Actions"
        extra={[
          <LastUpdated key="updated" value={lastUpdated} />,
          <Input
            key="search"
            placeholder="Search actions..."
            prefix={<SearchOutlined />}
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
            style={{ width: 200 }}
            allowClear
          />,
          <Select
            key="enabled"
            allowClear
            placeholder="Enabled"
            style={{ width: 160 }}
            value={enabledFilter === undefined ? undefined : String(enabledFilter)}
            onChange={(value) => {
              setPage(1);
              setEnabledFilter(value === undefined ? undefined : value === 'true');
            }}
            options={[
              { value: 'true', label: 'Enabled' },
              { value: 'false', label: 'Disabled' },
            ]}
          />,
          <AutoRefreshButton
            key="refresh"
            value={refreshInterval}
            onChange={setRefreshInterval}
            onRefresh={refresh}
            loading={actionsQuery.fetching}
          />,
        ]}
      />

      <Table
        dataSource={filtered}
        columns={columns}
        rowKey={(record) => record.name || JSON.stringify(record)}
        // The row leads to the detail screen; from the keyboard the link in the Name column does that.
        onRow={(record) => rowClickProps(record.name ? `/actions/${record.name}` : undefined, navigate)}
        loading={loading}
        locale={{
          emptyText: (
            <EmptyState
              title="No actions match these filters"
              description="Change the search text or the enabled filter."
              action={
                <Button
                  size="small"
                  onClick={() => {
                    setSearchText('');
                    setEnabledFilter(undefined);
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