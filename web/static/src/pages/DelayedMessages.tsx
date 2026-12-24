import { useState, useEffect, useRef } from 'react';
import { Table, Button, Space, Popconfirm, Typography, Input, Tag, Select, Alert } from 'antd';
import { DeleteOutlined, SearchOutlined } from '@ant-design/icons';
import { apiClient } from '../api/client';
import { errorToastText } from '../utils/errors';
import { showErrorToast, showSuccessToast } from '../utils/toast';
import { AutoRefreshButton } from '../components/AutoRefreshButton';
import { CodeBlock } from '../components/CodeBlock';
import { CopyableId } from '../components/CopyableId';
import { EmptyState } from '../components/EmptyState';
import { LastUpdated } from '../components/LastUpdated';
import { PageHeader } from '../components/PageHeader';
import { useAutoRefresh } from '../hooks/useAutoRefresh';
import { useAutoRefreshInterval } from '../hooks/useAutoRefreshInterval';
import { useAsyncData } from '../hooks/useAsyncData';
import type { ColumnsType } from 'antd/es/table';

const { Text } = Typography;

// PAGE_SIZE — the page size: the server returns at most this many records.
const PAGE_SIZE = 200;

export function DelayedMessages() {
  const [action, setAction] = useState<string | undefined>(undefined);
  const [actionOptions, setActionOptions] = useState<{ value: string; label: string }[]>([]);
  const [searchText, setSearchText] = useState('');
  const [selectedRowKeys, setSelectedRowKeys] = useState<React.Key[]>([]);
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('delayed-messages');
  // Server-side pages: the current page cursor and remembered cursors for "back".
  const [page, setPage] = useState(1);
  const [cursor, setCursor] = useState('');
  const cursorByPage = useRef<Record<number, string>>({ 1: '' });

  // Cancelling the previous request and protection from a "late" response live in useAsyncData.
  const messagesQuery = useAsyncData(
    (signal) => apiClient.getQueueMessages('DelayJobs', action, signal, PAGE_SIZE, cursor),
    [action, cursor],
    { onError: (err) => showErrorToast(errorToastText('Failed to load', err)) },
  );

  const messagesPage = messagesQuery.data;
  // The server returns a page (`limit` ≤ 1000), not the whole queue: `total` is the full delayed
  // queue length of the Action, `next_cursor` is the next page cursor.
  const messages = (messagesPage?.messages ?? []) as Record<string, unknown>[];
  const totalMessages = messagesPage?.total ?? messages.length;
  const hasPages = totalMessages > PAGE_SIZE;
  const loading = messagesQuery.loading;
  const lastUpdated = messagesQuery.updatedAt;

  useEffect(() => {
    apiClient
      .getActions({ page_size: 100 })
      .then((data) => {
        setActionOptions((data?.items ?? []).map((a) => ({ value: a.name, label: a.name })));
      })
      .catch(() => {
        setActionOptions([]);
      });
  }, []);

  const refresh = useAutoRefresh(messagesQuery.reload, refreshInterval);

  // Server-side pages: forward via `next_cursor`, back via a remembered cursor.
  const handlePageChange = (nextPage: number) => {
    if (nextPage === page) {
      return;
    }

    if (nextPage > page) {
      const next = messagesPage?.next_cursor;
      if (!next) {
        return;
      }
      cursorByPage.current[nextPage] = next;
      setCursor(next);
    } else {
      setCursor(cursorByPage.current[nextPage] ?? '');
    }

    setSelectedRowKeys([]);
    setPage(nextPage);
  };

  const handleDelete = async (ids: string[]) => {
    try {
      const result = await apiClient.deleteQueueMessages('DelayJobs', ids, action);
      showSuccessToast(`Deleted ${result.deleted} message(s)`);
      setSelectedRowKeys([]);
      messagesQuery.reload();
    } catch (err) {
      showErrorToast(errorToastText('Failed to delete', err));
    }
  };

  const filteredMessages = (messages || []).filter((m) => {
    const id = String(m.id ?? '');
    const type = String(m.type ?? '');
    return (
      id.toLowerCase().includes(searchText.toLowerCase()) ||
      type.toLowerCase().includes(searchText.toLowerCase())
    );
  });

  const columns: ColumnsType<Record<string, unknown>> = [
    {
      title: 'ID',
      dataIndex: 'id',
      key: 'id',
      width: 200,
      render: (id: unknown) => <CopyableId id={id} />,
    },
    {
      title: 'Type',
      dataIndex: 'type',
      key: 'type',
      // The message type is a categorical value, not a status: a neutral chip without `color=…`.
      render: (v: unknown) => <Tag>{String(v ?? '-')}</Tag>,
    },
  ];

  const hasSelected = selectedRowKeys.length > 0;
  // Empty — nothing to delete: the bulk button must not go to the API with an empty list.
  const queueIsEmpty = messages.length === 0;

  return (
    <div>
      <PageHeader
        title="Delayed Messages"
        extra={[
          // The order is the same on all pages: load time → filters → auto-refresh →
          // actions. Otherwise "Last updated" moves elsewhere and has to be looked for.
          <LastUpdated key="updated" value={lastUpdated} />,
          <Select
            key="action"
            allowClear
            showSearch
            placeholder="Action"
            style={{ width: 220 }}
            value={action}
            onChange={(value) => {
              // Changing the Action is a new queue: pages start from the first one.
              cursorByPage.current = { 1: '' };
              setCursor('');
              setPage(1);
              setSelectedRowKeys([]);
              setAction(value);
            }}
            options={actionOptions}
          />,
          <Input
            key="search"
            placeholder="Search..."
            prefix={<SearchOutlined />}
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
            style={{ width: 280 }}
            allowClear
          />,
          <AutoRefreshButton
            key="refresh"
            value={refreshInterval}
            onChange={setRefreshInterval}
            onRefresh={refresh}
            loading={messagesQuery.fetching}
          />,
        ]}
      />

      {hasPages && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 16 }}
          message={`Showing ${messages.length} of ${totalMessages} messages (page ${page})`}
          description="Pages are fetched by server cursor; bulk actions apply to the messages on this page."
        />
      )}

      {!action && (
        <Text type="secondary" style={{ display: 'block', marginBottom: 16 }}>
          Select an action to view delayed messages
        </Text>
      )}

      {hasSelected && (
        <div style={{ marginBottom: 16 }}>
          <Space>
            <Text type="secondary">{selectedRowKeys.length} message(s) selected</Text>
            <Popconfirm
              title="Delete selected"
              description={`Permanently delete ${selectedRowKeys.length} message(s)?`}
              onConfirm={() => handleDelete(selectedRowKeys as string[])}
              okText="Yes"
              cancelText="No"
            >
              <Button danger icon={<DeleteOutlined />}>Delete Selected</Button>
            </Popconfirm>
          </Space>
        </div>
      )}

      <div style={{ marginBottom: 16 }}>
        <Popconfirm
          title="Delete all"
          description={`Permanently delete all ${messages.length} message(s)?`}
          disabled={queueIsEmpty}
          onConfirm={() => {
            const allIds = messages.map((m) => String(m.id ?? ''));
            handleDelete(allIds);
          }}
          okText="Yes"
          cancelText="No"
        >
          <Button danger icon={<DeleteOutlined />} disabled={queueIsEmpty}>
            Delete All
          </Button>
        </Popconfirm>
      </div>

      <Table
        rowKey="id"
        dataSource={filteredMessages}
        columns={columns}
        loading={loading}
        locale={{
          emptyText: (
            <EmptyState
              title="No delayed messages"
              description="Pick an action above to see the messages waiting for it."
            />
          ),
        }}
        pagination={{
          current: page,
          pageSize: PAGE_SIZE,
          total: totalMessages,
          showSizeChanger: false,
          hideOnSinglePage: true,
          showTotal: (total) => `${total} message(s)`,
          onChange: handlePageChange,
        }}
        rowSelection={{ selectedRowKeys, onChange: (keys) => setSelectedRowKeys(keys) }}
        expandable={{
          expandedRowRender: (record) => <CodeBlock value={record} maxHeight={400} />,
        }}
      />
    </div>
  );
}