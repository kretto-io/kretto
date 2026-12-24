import { useState } from 'react';
import { useParams } from 'react-router-dom';
import {
  Card,
  Descriptions,
  Button,
  Spin,
  Table,
  Tag,
  Tooltip,
  Typography,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import {
  ArrowLeftOutlined,
} from '@ant-design/icons';
import { apiClient } from '../api/client';
import { errorToastText } from '../utils/errors';
import { showErrorToast, showSuccessToast } from '../utils/toast';
import { EntityLink } from '../components/EntityLink';
import { AutoRefreshButton } from '../components/AutoRefreshButton';
import { descriptionsStyles } from '../components/descriptions';
import { LastUpdated } from '../components/LastUpdated';
import { PageHeader } from '../components/PageHeader';
import { StateTag } from '../components/StateTag';
import { useAutoRefresh } from '../hooks/useAutoRefresh';
import { useAutoRefreshInterval } from '../hooks/useAutoRefreshInterval';
import { useAsyncData } from '../hooks/useAsyncData';
import { useGoBack } from '../hooks/useGoBack';
import type { DeliveryAttempt } from '../types';

const { Title, Text } = Typography;

// The URL and method are written to the attempt history as a delta (first attempt and changes), so a dash means
// "same as the previous attempt" — the tooltip explains this on hover.
const unchangedTargetHint = 'Unchanged — same as the previous attempt';

// The result passport appears only with the final outcome: while the execution has not finished,
// a dash means "not fixed yet", not "empty reason".
const outcomeNotFixedHint = 'Not fixed yet — the outcome is recorded once the execution reaches a final result';

// `reason` stays empty even for a fixed outcome if the cluster did not publish the Job terminal condition
// (k8s < 1.31): there is no data to recover the reason from.
const reasonUnavailableHint = 'No terminal Job condition — the cluster did not publish the failure reason';

const attemptColumns: ColumnsType<DeliveryAttempt> = [
  {
    title: 'Attempt',
    dataIndex: 'attemptNumber',
    key: 'attemptNumber',
    width: 110,
    render: (v: number | undefined, r: DeliveryAttempt) => (r.replay ? <Tag color="geekblue">Replay</Tag> : v ?? '-'),
  },
  {
    title: 'Timestamp',
    dataIndex: 'timestamp',
    key: 'timestamp',
    render: (v: string | undefined) => v || '-',
  },
  {
    title: 'Method',
    dataIndex: 'method',
    key: 'method',
    width: 100,
    render: (v: string | undefined, r: DeliveryAttempt) =>
      r.replay ? '-' : v || <Tooltip title={unchangedTargetHint}><Text type="secondary">—</Text></Tooltip>,
  },
  {
    title: 'Address',
    dataIndex: 'url',
    key: 'url',
    ellipsis: true,
    render: (v: string | undefined, r: DeliveryAttempt) => {
      if (r.replay) return '-';

      return v ? <Text code>{v}</Text> : <Tooltip title={unchangedTargetHint}><Text type="secondary">—</Text></Tooltip>;
    },
  },
  {
    title: 'Status Code',
    dataIndex: 'statusCode',
    key: 'statusCode',
    width: 120,
    render: (v: number | undefined, r: DeliveryAttempt) =>
      r.replay ? '-' : (v === 0 ? <Tag>0</Tag> : <Tag color={v && v < 400 ? 'success' : 'error'}>{v}</Tag>),
  },
  {
    title: 'Duration',
    dataIndex: 'duration',
    key: 'duration',
    width: 160,
    render: (v: string | undefined, r: DeliveryAttempt) => (r.replay ? '-' : v || '-'),
  },
  {
    title: 'Error',
    dataIndex: 'error',
    key: 'error',
    render: (v: string | undefined, r: DeliveryAttempt) => {
      if (r.replay) return <Text type="secondary">{v || 'manual replay'}</Text>;

      return v ? <Text type="danger" style={{ whiteSpace: 'pre-wrap' }}>{v}</Text> : '-';
    },
  },
];

export function ActionExecutionDetail() {
  const { id } = useParams<{ id: string }>();
  const goBack = useGoBack('/action-executions');
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('action-execution-detail');
  const [replaying, setReplaying] = useState(false);

  // Cancelling the previous request and protection from a "late" response live in useAsyncData.
  const executionQuery = useAsyncData(
    (signal) => (id ? apiClient.getActionExecution(id, signal) : Promise.resolve(null)),
    [id],
  );

  const execution = executionQuery.data ?? null;
  const loading = executionQuery.loading;
  const lastUpdated = executionQuery.updatedAt;

  // Manual delivery replay: available only for Failed (the server returns 409 for other states)
  const handleReplay = async () => {
    if (!id) return;
    setReplaying(true);
    try {
      await apiClient.replayDelivery(id);
      showSuccessToast('Delivery replay requested');
      await executionQuery.reload();
    } catch (err) {
      showErrorToast(errorToastText('Failed to replay delivery', err));
    } finally {
      setReplaying(false);
    }
  };

  const refresh = useAutoRefresh(executionQuery.reload, refreshInterval);

  if (loading) {
    return <div style={{ textAlign: 'center', padding: 100 }}><Spin size="large" /></div>;
  }

  if (!execution) {
    return (
      <div style={{ textAlign: 'center', padding: 100 }}>
        <Title level={4}>Action execution not found</Title>
        <Button onClick={goBack}>Back</Button>
      </div>
    );
  }

  const delivery = execution.delivery;
  const outcome = execution.outcome;

  // The last delivery error (ignoring replay markers) — shows why delivery failed without reading the table
  const attempts = delivery?.attempts ?? [];
  const lastError = [...attempts].reverse().find((a) => !a.replay && a.error)?.error;

  return (
    <div>
      <PageHeader
        title={`Action Execution: ${execution.name}`}
        before={
          <Button icon={<ArrowLeftOutlined />} onClick={goBack}>
            Back
          </Button>
        }
        extra={[
          <LastUpdated key="updated" value={lastUpdated} />,
          <AutoRefreshButton
            key="refresh"
            value={refreshInterval}
            onChange={setRefreshInterval}
            onRefresh={refresh}
            loading={executionQuery.fetching}
          />,
        ]}
      />

      <Card title="Details">
        <Descriptions bordered column={{ xs: 1, sm: 2 }} styles={descriptionsStyles}>
          <Descriptions.Item label="Name">{execution.name}</Descriptions.Item>
          <Descriptions.Item label="Action">
            {execution.action ? <EntityLink to={`/actions/${execution.action}`}>{execution.action}</EntityLink> : '-'}
          </Descriptions.Item>
          <Descriptions.Item label="Job Name">
            {execution.job_name ? (
              <EntityLink to={`/jobs/${execution.id ?? execution.job_name}`}>{execution.job_name}</EntityLink>
            ) : (
              '-'
            )}
          </Descriptions.Item>
          <Descriptions.Item label="Start Time">{execution.start_time || '-'}</Descriptions.Item>
        </Descriptions>
      </Card>

      <Card title="Status" style={{ marginTop: 16 }}>
        <Descriptions bordered column={{ xs: 1, sm: 2 }} styles={descriptionsStyles}>
          {/* "Execution state" — the execution outcome (the result), not the current Job state:
              the live state is looked up in the Job API via the Job Name link above. */}
          <Descriptions.Item label="Execution state">
            <StateTag state={execution.state} />
          </Descriptions.Item>
          <Descriptions.Item label="Duration">{execution.duration ?? '-'}</Descriptions.Item>
          <Descriptions.Item label="Attempts">{execution.attempts ?? '-'}</Descriptions.Item>
          <Descriptions.Item label="Last Start Time">{execution.last_start_time || '-'}</Descriptions.Item>
        </Descriptions>
      </Card>

      {/* Outcome — the result passport (`status.outcome`): fixed once on the first final outcome and
          never changes afterwards, so the completion time and reason cannot be recovered after the Job is deleted —
          we show them from the record rather than the Job API. The passport duration
          is not duplicated separately: `duration` above for a fixed execution is `outcome.duration`.
          The live Job state is still looked up via the Job Name link. */}
      <Card title="Outcome" style={{ marginTop: 16 }}>
        {outcome ? (
          <Descriptions bordered column={{ xs: 1, sm: 2 }} styles={descriptionsStyles}>
            <Descriptions.Item label="Finished At">{outcome.finishedAt || '-'}</Descriptions.Item>
            <Descriptions.Item label="Reason">
              {outcome.reason || (
                <Tooltip title={reasonUnavailableHint}>
                  <Text type="secondary">—</Text>
                </Tooltip>
              )}
            </Descriptions.Item>
          </Descriptions>
        ) : (
          <Text type="secondary">{outcomeNotFixedHint}</Text>
        )}
      </Card>

      {delivery && (
        <Card
          title="Delivery"
          style={{ marginTop: 16 }}
          extra={
            delivery.state === 'Failed' ? (
              <Button size="small" loading={replaying} onClick={handleReplay}>
                Replay
              </Button>
            ) : null
          }
        >
          <Descriptions bordered column={{ xs: 1, sm: 2 }} styles={descriptionsStyles}>
            <Descriptions.Item label="State">{delivery.state || '-'}</Descriptions.Item>
            <Descriptions.Item label="Last Attempt At">{delivery.lastAttemptAt || '-'}</Descriptions.Item>
            <Descriptions.Item label="Next Retry Time">{delivery.nextRetryTime || '-'}</Descriptions.Item>
            {lastError && (
              <Descriptions.Item label="Last Error">
                <Text type="danger" style={{ whiteSpace: 'pre-wrap' }}>{lastError}</Text>
              </Descriptions.Item>
            )}
          </Descriptions>

          {delivery.attempts && delivery.attempts.length > 0 && (
            <Table
              style={{ marginTop: 16 }}
              dataSource={delivery.attempts}
              columns={attemptColumns}
              rowKey={(r) => `${r.attemptNumber}-${r.timestamp}`}
              pagination={false}
            />
          )}
        </Card>
      )}
    </div>
  );
}