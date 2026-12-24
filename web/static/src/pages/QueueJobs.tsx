import { useRef, useState } from 'react';
import { Table, Input, Tag, Alert } from 'antd';
import { SearchOutlined } from '@ant-design/icons';
import { apiClient } from '../api/client';
import { errorToastText } from '../utils/errors';
import { showErrorToast } from '../utils/toast';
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

// The page works only with the main queue.
const QUEUE_TYPE = 'QueueJobs';

// PAGE_SIZE — the page size: the server returns at most this many records.
const PAGE_SIZE = 200;

/**
 * The main queue: messages waiting for a worker. The screen only reads the queue
 * (`GET /api/v1/queue/QueueJobs/messages`): deleting a record here is a lost task, so
 * there are no bulk actions, unlike DLQ and Delayed Messages.
 */
export function QueueJobs() {
  const [searchText, setSearchText] = useState('');
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('queue-jobs');
  // Server-side pages: the current page cursor and remembered cursors for "back".
  const [page, setPage] = useState(1);
  const [cursor, setCursor] = useState('');
  const cursorByPage = useRef<Record<number, string>>({ 1: '' });

  // Cancelling the previous request and protection from a "late" response live in useAsyncData.
  const messagesQuery = useAsyncData(
    (signal) => apiClient.getQueueMessages(QUEUE_TYPE, undefined, signal, PAGE_SIZE, cursor),
    [cursor],
    { onError: (err) => showErrorToast(errorToastText('Failed to load', err)) },
  );

  const messagesPage = messagesQuery.data;
  // The server returns a page (`limit` ≤ 1000), not the whole queue: `total` is the full main
  // queue length, `next_cursor` is the next page cursor.
  const messages = (messagesPage?.messages ?? []) as Record<string, unknown>[];
  const totalMessages = messagesPage?.total ?? messages.length;
  const hasPages = totalMessages > PAGE_SIZE;
  const loading = messagesQuery.loading;
  const lastUpdated = messagesQuery.updatedAt;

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

    setPage(nextPage);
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
    {
      title: 'User ID',
      dataIndex: 'user_id',
      key: 'user_id',
      ellipsis: true,
      // user_id is an arbitrary string of the calling IS: do not truncate the data, only the layout
      render: (v: unknown) => String(v ?? '') || '-',
    },
    {
      title: 'Source',
      dataIndex: 'source',
      key: 'source',
      // Launch source (api/manual/...) is a categorical value: a neutral chip; the field is
      // omitempty, so without source it is a dash, not an empty chip.
      render: (v: unknown) => (v ? <Tag>{String(v)}</Tag> : '-'),
    },
  ];

  return (
    <div>
      <PageHeader
        title="Queue Jobs"
        extra={[
          // The order is the same on all pages: load time → filters → auto-refresh.
          <LastUpdated key="updated" value={lastUpdated} />,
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
          description="Pages are fetched by server cursor; the queue is read-only here."
        />
      )}

      <Table
        rowKey="id"
        dataSource={filteredMessages}
        columns={columns}
        loading={loading}
        locale={{
          emptyText: (
            <EmptyState
              title="Queue is empty"
              description="Jobs wait here until a worker picks them up."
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
        expandable={{
          expandedRowRender: (record) => <CodeBlock value={record} maxHeight={400} />,
        }}
      />
    </div>
  );
}
