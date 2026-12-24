import { useParams } from 'react-router-dom';
import {
  Card,
  Descriptions,
  Tag,
  Button,
  Space,
  Spin,
  Typography,
  theme as antdTheme,
} from 'antd';
import {
  ArrowLeftOutlined,
} from '@ant-design/icons';
import { apiClient } from '../api/client';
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

const { Title } = Typography;

export function ActionDetail() {
  const { name } = useParams<{ name: string }>();
  const goBack = useGoBack('/actions');
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('action-detail');
  const { token } = antdTheme.useToken();

  // Cancelling the previous request and protection from a "late" response live in useAsyncData.
  const actionQuery = useAsyncData(
    (signal) => (name ? apiClient.getAction(name, signal) : Promise.resolve(null)),
    [name],
  );

  const action = actionQuery.data ?? null;
  const loading = actionQuery.loading;
  const lastUpdated = actionQuery.updatedAt;
  const refresh = useAutoRefresh(actionQuery.reload, refreshInterval);

  if (loading) {
    return (
      <div style={{ textAlign: 'center', padding: 100 }}>
        <Spin size="large" />
      </div>
    );
  }

  if (!action) {
    return (
      <div style={{ textAlign: 'center', padding: 100 }}>
        <Title level={4}>Action not found</Title>
        <Button onClick={goBack}>Back</Button>
      </div>
    );
  }

  const params = action.spec.params;

  const parallelism = action.spec.spec?.parallelism ?? 1;
  const completions = action.spec.spec?.completions;
  // Derivation rule: explicit value, otherwise parallelism (when > 1), otherwise 1
  const effectiveCompletions = completions ?? parallelism;
  const fanOut = parallelism > 1 || effectiveCompletions > 1;

  return (
    <div>
      <PageHeader
        title={`Action: ${action.name}`}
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
            loading={actionQuery.fetching}
          />,
        ]}
      />

      <Card title="Action Details">
        <Descriptions bordered column={{ xs: 1, sm: 2 }} styles={descriptionsStyles}>
          <Descriptions.Item label="Name">
            <Typography.Text code>{action.name}</Typography.Text>
          </Descriptions.Item>
          <Descriptions.Item label="Enabled">
            {/* The enabled status is "dot + word": the preset chip `Tag color="success"`
                in the light theme gives 2.64:1 (`theme/contrast.test.ts`). */}
            <StateTag state={params?.enabled ? 'Enabled' : 'Disabled'} />
          </Descriptions.Item>
          <Descriptions.Item label="Limit (pods)">
            {params?.limit ?? '-'}
          </Descriptions.Item>
          <Descriptions.Item label="Parallelism">
            {parallelism}
            {/* The execution shape is a categorical value: a neutral chip, with no colour semantics. */}
            <Tag style={{ marginLeft: 8 }}>{fanOut ? 'fan-out' : 'single pod'}</Tag>
          </Descriptions.Item>
          <Descriptions.Item label="Completions">
            {completions ?? `= ${effectiveCompletions}`}
          </Descriptions.Item>
          <Descriptions.Item label="Manual Run">
            {/* The run method is a categorical value (Manual/Auto): a neutral chip, not a status. */}
            <Tag>{params?.manualRun ? 'Manual' : 'Auto'}</Tag>
          </Descriptions.Item>
          <Descriptions.Item label="Schedule">
            {action.spec.cron?.schedule || '-'}
          </Descriptions.Item>
          <Descriptions.Item label="Time Zone">
            {action.spec.cron?.timeZone || '-'}
          </Descriptions.Item>
          <Descriptions.Item label="Image">
            {action.spec.spec?.container?.image || '-'}
          </Descriptions.Item>
        </Descriptions>
      </Card>

      <Card title="Related" style={{ marginTop: 16 }}>
        <Space size="large" wrap>
          <EntityLink to={`/jobs?action=${action.name}`}>View Jobs</EntityLink>
          <EntityLink to={`/action-executions?action=${action.name}`}>View Executions</EntityLink>
          <EntityLink to={`/cronjobs?action=${action.name}`}>View CronJobs</EntityLink>
        </Space>
      </Card>

      <Card title="Full Configuration" style={{ marginTop: 16 }}>
        <pre
          style={{
            background: token.colorFillQuaternary,
            padding: 16,
            borderRadius: token.borderRadiusLG,
            fontSize: 13,
            lineHeight: 1.6,
            overflow: 'auto',
            maxHeight: '60vh',
            margin: 0,
          }}
        >
          {JSON.stringify(action.spec, null, 2)}
        </pre>
      </Card>
    </div>
  );
}