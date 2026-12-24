import { useRef, useState } from 'react';
import { Table, Button, Dropdown, Space, Popconfirm, Typography, Input, Tag, Modal, Alert } from 'antd';
import {
  DeleteOutlined,
  SendOutlined,
  SearchOutlined,
  ExclamationCircleOutlined,
  EditOutlined,
  MoreOutlined,
} from '@ant-design/icons';
import { apiClient } from '../api/client';
import { errorToastText } from '../utils/errors';
import { showErrorToast, showSuccessToast, showWarningToast } from '../utils/toast';
import { blockedReasonsSummary, filterRequeueBlocked, formatSkipped, requeueBlockedReason } from '../utils/requeue';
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

// The page works only with the Dead Letter Queue.
const QUEUE_TYPE = 'DeadLetterJobs';

// PAGE_SIZE — the page size: the server returns at most this many records.
const PAGE_SIZE = 200;

export function DLQView() {
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('dlq');
  const [selectedRowKeys, setSelectedRowKeys] = useState<React.Key[]>([]);
  const [searchText, setSearchText] = useState('');
  const [editModalOpen, setEditModalOpen] = useState(false);
  const [editingMessage, setEditingMessage] = useState<Record<string, unknown> | null>(null);
  const [editContent, setEditContent] = useState('');
  const [editError, setEditError] = useState('');
  // Server-side pages: the current page cursor + remembered cursors ("back" without a new request
  // for the first page cursor).
  const [page, setPage] = useState(1);
  const [cursor, setCursor] = useState('');
  const cursorByPage = useRef<Record<number, string>>({ 1: '' });

  const title = 'Dead Letter Queue';

  // Cancelling the previous request and protection from a "late" response live in useAsyncData.
  // On error the last successful data is kept; the toast is shown by onError.
  const messagesQuery = useAsyncData(
    (signal) => apiClient.getQueueMessages(QUEUE_TYPE, undefined, signal, PAGE_SIZE, cursor),
    [cursor],
    { onError: (err) => showErrorToast(errorToastText('Failed to load', err)) },
  );

  const messagesPage = messagesQuery.data;
  // The server returns a page (`limit` ≤ 1000), not the whole queue: `total` is the full DLQ length,
  // `next_cursor` is the next page cursor.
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

    setSelectedRowKeys([]);
    setPage(nextPage);
  };

  const handleDelete = async (ids: string[]) => {
    try {
      const result = await apiClient.deleteQueueMessages(QUEUE_TYPE, ids);
      showSuccessToast(`Deleted ${result.deleted} message(s)`);
      setSelectedRowKeys([]);
      messagesQuery.reload();
    } catch (err) {
      showErrorToast(errorToastText('Failed to delete', err));
    }
  };

  const handleEdit = (record: Record<string, unknown>) => {
    // Only the inner task part of the DLQ message is edited
    const innerTask = record.task ?? record;
    setEditingMessage(record);
    setEditContent(JSON.stringify(innerTask, null, 2));
    setEditError('');
    setEditModalOpen(true);
  };

  const handleSave = async () => {
    let newTask: unknown;
    try {
      newTask = JSON.parse(editContent);
    } catch {
      setEditError('Invalid JSON format');
      return;
    }
    try {
      // Sends the full DLQ object with the updated task
      const updated = { ...editingMessage, task: newTask };
      await apiClient.updateQueueMessage(QUEUE_TYPE, String(editingMessage?.id), updated);
      // An edit may change task.id — the DLQ record id follows task.id (backend), so the previous
      // selected id no longer exists: reset the selection so bulk does not go to not_found
      const nextTaskId = typeof newTask === 'object' && newTask !== null
        ? (newTask as Record<string, unknown>).id
        : undefined;
      if (nextTaskId !== undefined && String(nextTaskId) !== String(editingMessage?.id ?? '')) {
        setSelectedRowKeys([]);
      }
      showSuccessToast('Message updated');
      setEditModalOpen(false);
      messagesQuery.reload();
    } catch (err) {
      setEditError(errorToastText('Failed to update', err));
    }
  };

  const handleRequeue = async (ids: string[]) => {
    const requested = ids.length > 0 ? ids.length : messages.length;

    try {
      // skipped is the only source of reasons: the server knows them exactly (including the race
      // with the auto-processor). The UI no longer derives the reason from the error field text.
      const { requeued, skipped, remaining } = await apiClient.requeueQueueMessages(QUEUE_TYPE, ids);
      setSelectedRowKeys([]);
      messagesQuery.reload();

      const skippedText = formatSkipped(skipped);

      if (requeued === 0) {
        // requeued=0 is not success. The reason comes from skipped, otherwise the messages were
        // already returned by the auto-processor (they are gone from the DLQ, and there are no skips either).
        showWarningToast(skippedText
          ? `Nothing was requeued: ${skippedText}.`
          : 'Nothing was requeued: the messages were already returned automatically or are no longer in the queue.');

        return;
      }

      if (remaining && remaining > 0) {
        // An explicit pass over the whole queue processed only part of it: the client sees the remainder, not
        // "all done" (a bulk action must be observable).
        showWarningToast(`Requeued ${requeued} message(s); ${remaining} still in the queue — run again to continue.`);

        return;
      }

      if (requeued < requested) {
        showWarningToast(`Requeued ${requeued} of ${requested}${skippedText ? ` — skipped: ${skippedText}` : ''}.`);

        return;
      }

      showSuccessToast(`Requeued ${requeued} message(s)`);
    } catch (err) {
      showErrorToast(errorToastText('Failed to requeue', err));
    }
  };

  const filteredMessages = (messages || []).filter((m) => {
    const id = String(m.id ?? '');
    const error = String(m.error ?? '');
    return id.toLowerCase().includes(searchText.toLowerCase()) ||
           error.toLowerCase().includes(searchText.toLowerCase());
  });

  const columns: ColumnsType<Record<string, unknown>> = [
    {
      title: 'ID',
      dataIndex: 'id',
      key: 'id',
      // The task id is up to 63 characters (DNS-1123 label): 200px truncated even a UUID (36 characters).
      width: 360,
      render: (id: unknown) => <CopyableId id={id} />,
    },
    {
      title: 'Error',
      dataIndex: 'error',
      key: 'error',
      ellipsis: true,
      render: (error: unknown) => (
        <Tag color="error" icon={<ExclamationCircleOutlined />}>
          {String(error ?? '-')}
        </Tag>
      ),
    },
    {
      title: 'Created At',
      dataIndex: 'created_at',
      key: 'created_at',
      width: 180,
      render: (v: unknown) => typeof v === 'string' ? new Date(v).toLocaleString() : '-',
    },
    {
      title: 'Updated At',
      dataIndex: 'updated_at',
      key: 'updated_at',
      width: 180,
      render: (v: unknown) => typeof v === 'string' ? new Date(v).toLocaleString() : '-',
    },
    {
      // Not "Actions": the section and the entity are Actions/Action — the row management column must not be called that
      title: 'Manage',
      key: 'actions',
      width: 100,
      render: (_: unknown, record: Record<string, unknown>) => (
        <Dropdown
          trigger={['click']}
          menu={{
            items: [
              { key: 'edit', icon: <EditOutlined />, label: 'Edit' },
              { key: 'delete', icon: <DeleteOutlined />, label: 'Delete', danger: true },
            ],
            onClick: ({ key, domEvent }) => {
              // As in the other tables: a click on a menu item is handled here and does not bubble.
              domEvent.stopPropagation();

              if (key === 'edit') {
                handleEdit(record);
              } else if (key === 'delete') {
                // Deleting from the DLQ is irreversible (like Delete Selected/Delete All) — ask for confirmation.
                const id = String(record.id ?? '');

                Modal.confirm({
                  title: 'Delete message',
                  content: `Permanently delete message ${id}?`,
                  okText: 'Yes',
                  cancelText: 'No',
                  okButtonProps: { danger: true },
                  onOk: () => handleDelete([id]),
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

  const hasSelected = selectedRowKeys.length > 0;
  // An empty queue: bulk actions must not go to the API with an empty list.
  const queueIsEmpty = messages.length === 0;

  // messages the server definitely will not return — by the machine reason code
  // (undefined_type_task / manual_run_disabled / unrecognized_format / validation_failed).
  const blockedMessages = filterRequeueBlocked(messages);
  const blockedCount = blockedMessages.length;
  const blockedReason = blockedReasonsSummary(blockedMessages);
  const allBlocked = messages.length > 0 && blockedCount === messages.length;
  const selectedAllBlocked =
    selectedRowKeys.length > 0 &&
    selectedRowKeys.map(String).every((id) => {
      const found = messages.find((m) => String(m.id ?? '') === id);

      return found ? requeueBlockedReason(found) !== null : false;
    });
  const requeueAllDisabled = queueIsEmpty || allBlocked;

  return (
    <div>
      <PageHeader
        title={title}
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
          description="Pages are fetched by server cursor; bulk actions apply to the messages on this page."
        />
      )}

      {blockedCount > 0 && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 16 }}
          message={`${blockedCount} message(s) cannot be requeued: ${blockedReason}`}
          description="Requeue is a no-op for these messages: create/enable the Action (or enable manual run for a cron Action) — valid messages are requeued automatically."
        />
      )}

      {hasSelected && (
        <div style={{ marginBottom: 16 }}>
          <Space>
            <Text type="secondary">{selectedRowKeys.length} message(s) selected</Text>
            <Popconfirm title="Requeue selected"
              description={selectedAllBlocked
                ? `Nothing to requeue: ${blockedReason}.`
                : `Move ${selectedRowKeys.length} message(s) back to main queue?`}
              disabled={selectedAllBlocked}
              onConfirm={() => handleRequeue(selectedRowKeys as string[])} okText="Yes" cancelText="No">
              <Button
                icon={<SendOutlined />}
                disabled={selectedAllBlocked}
                title={selectedAllBlocked ? `Cannot requeue: ${blockedReason}` : undefined}
              >
                Requeue Selected
              </Button>
            </Popconfirm>
            <Popconfirm title="Delete selected"
              description={`Permanently delete ${selectedRowKeys.length} message(s)?`}
              onConfirm={() => handleDelete(selectedRowKeys as string[])} okText="Yes" cancelText="No">
              <Button danger icon={<DeleteOutlined />}>Delete Selected</Button>
            </Popconfirm>
          </Space>
        </div>
      )}

      <div style={{ marginBottom: 16 }}>
        <Space>
          <Popconfirm title="Requeue all"
            description={allBlocked
              ? `Nothing to requeue: ${blockedReason}.`
              : `Move all ${messages.length} message(s) back to main queue?`}
            disabled={requeueAllDisabled}
            onConfirm={() => handleRequeue([])} okText="Yes" cancelText="No">
            <Button
              type="primary"
              icon={<SendOutlined />}
              disabled={requeueAllDisabled}
              title={allBlocked ? `Cannot requeue: ${blockedReason}` : undefined}
            >
              Requeue All
            </Button>
          </Popconfirm>
          <Popconfirm title="Delete all" description={`Permanently delete all ${messages.length} message(s)?`}
            disabled={queueIsEmpty}
            onConfirm={() => { const allIds = messages.map((m) => String(m.id ?? '')); handleDelete(allIds); }}
            okText="Yes" cancelText="No">
            <Button danger icon={<DeleteOutlined />} disabled={queueIsEmpty}>Delete All</Button>
          </Popconfirm>
        </Space>
      </div>

      <Table rowKey="id" dataSource={filteredMessages} columns={columns} loading={loading}
        locale={{
          emptyText: (
            <EmptyState
              title="Dead letter queue is empty"
              description="Messages land here when an action fails and retries are exhausted."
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
        expandable={{ expandedRowRender: (record) => <CodeBlock value={record} maxHeight={400} /> }}
      />

      <Modal title={`Edit Message ${editingMessage?.id ?? ''}`} open={editModalOpen} maskClosable={false}
        onOk={handleSave} onCancel={() => setEditModalOpen(false)} okText="Save" width={800}>
        {editError && <Typography.Text type="danger" style={{ display: 'block', marginBottom: 8 }}>{editError}</Typography.Text>}
        <Input.TextArea rows={20} value={editContent}
          onChange={(e) => { setEditContent(e.target.value); setEditError(''); }}
          style={{ fontFamily: 'monospace', fontSize: 13 }} />
      </Modal>
    </div>
  );
}