import { useParams, useNavigate } from 'react-router-dom';
import {
  Card,
  Descriptions,
  Button,
  Spin,
  Typography,
  Popconfirm,
} from 'antd';
import {
  ArrowLeftOutlined,
  DeleteOutlined,
  PauseCircleOutlined,
  PlayCircleOutlined,
  HistoryOutlined,
  ProfileOutlined,
} from '@ant-design/icons';
import { apiClient } from '../api/client';
import { errorToastText } from '../utils/errors';
import { showErrorToast, showSuccessToast } from '../utils/toast';
import { EntityLink } from '../components/EntityLink';
import { StateTag } from '../components/StateTag';
import { AutoRefreshButton } from '../components/AutoRefreshButton';
import { descriptionsStyles } from '../components/descriptions';
import { LastUpdated } from '../components/LastUpdated';
import { PageHeader } from '../components/PageHeader';
import { useAutoRefresh } from '../hooks/useAutoRefresh';
import { useAutoRefreshInterval } from '../hooks/useAutoRefreshInterval';
import { useAsyncData } from '../hooks/useAsyncData';
import { useGoBack } from '../hooks/useGoBack';

const { Title } = Typography;

export function JobDetail() {
  const { id } = useParams<{ id: string }>();
  const navigate = useNavigate();
  const goBack = useGoBack('/jobs');
  const [refreshInterval, setRefreshInterval] = useAutoRefreshInterval('job-detail');

  // Cancelling the previous request and protection from a "late" response live in useAsyncData.
  const jobQuery = useAsyncData(
    (signal) => (id ? apiClient.getJob(id, signal) : Promise.resolve(null)),
    [id],
    { onError: (err) => showErrorToast(errorToastText('Failed to load job', err)) },
  );

  const job = jobQuery.data ?? null;
  const loading = jobQuery.loading;
  const lastUpdated = jobQuery.updatedAt;
  const refresh = useAutoRefresh(jobQuery.reload, refreshInterval);

  const handleDelete = async () => {
    if (!id) return;
    try {
      await apiClient.deleteJob(id);
      showSuccessToast(`Job ${id} deleted`);
      navigate('/jobs');
    } catch (err) {
      showErrorToast(errorToastText('Failed to delete job', err));
    }
  };

  const handleSuspend = async () => {
    if (!id) return;
    try {
      await apiClient.suspendJob(id);
      showSuccessToast(`Job ${id} suspended`);
      jobQuery.reload();
    } catch (err) {
      showErrorToast(errorToastText('Failed to suspend job', err));
    }
  };

  const handleResume = async () => {
    if (!id) return;
    try {
      await apiClient.resumeJob(id);
      showSuccessToast(`Job ${id} resumed`);
      jobQuery.reload();
    } catch (err) {
      showErrorToast(errorToastText('Failed to resume job', err));
    }
  };

  if (loading) {
    return (
      <div style={{ textAlign: 'center', padding: 100 }}>
        <Spin size="large" />
      </div>
    );
  }

  if (!job) {
    return (
      <div style={{ textAlign: 'center', padding: 100 }}>
        <Title level={4}>Job not found</Title>
        <Button onClick={goBack}>Back</Button>
      </div>
    );
  }

  return (
    <div>
      <PageHeader
        title={`Job: ${job.name}`}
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
            loading={jobQuery.fetching}
          />,
          // The execution is an `ActionExecution` record 1:1 with the Job, and its name equals the Job name
          // (`internal/controller/actionexecution/job_event_handler.go`: `Name: event.Name`), so
          // we link to it directly: the operator needs this Job's result and delivery, not a list.
          // `All Executions` stays for history — there you can filter by Action/Job and see all runs at once.
          <Button
            key="execution"
            icon={<ProfileOutlined />}
            onClick={() => navigate(`/action-executions/${job.name}`)}
          >
            Open Execution
          </Button>,
          <Button
            key="executions"
            icon={<HistoryOutlined />}
            onClick={() =>
              navigate(
                job.action
                  ? `/action-executions?action=${job.action}&id=${job.id ?? job.name}`
                  : `/action-executions?id=${job.id ?? job.name}`,
              )
            }
          >
            All Executions
          </Button>,
          job.suspend ? (
            <Button key="resume" icon={<PlayCircleOutlined />} onClick={handleResume}>
              Resume
            </Button>
          ) : (
            <Button key="suspend" icon={<PauseCircleOutlined />} onClick={handleSuspend}>
              Suspend
            </Button>
          ),
          <Popconfirm
            key="delete"
            title="Delete job"
            description={`Are you sure you want to delete ${job.name}?`}
            onConfirm={handleDelete}
            okText="Yes"
            cancelText="No"
          >
            <Button danger icon={<DeleteOutlined />}>
              Delete
            </Button>
          </Popconfirm>,
        ]}
      />

      <Card title="Job Details">
        <Descriptions bordered column={{ xs: 1, sm: 2 }} styles={descriptionsStyles}>
          <Descriptions.Item label="Name">
            <Typography.Text code>{job.name}</Typography.Text>
          </Descriptions.Item>
          <Descriptions.Item label="Action">
            {job.action ? <EntityLink to={`/actions/${job.action}`}>{job.action}</EntityLink> : '-'}
          </Descriptions.Item>
          <Descriptions.Item label="State">
            <StateTag state={job.state} />
          </Descriptions.Item>
          <Descriptions.Item label="Reason">
            {job.reason ?? '-'}
          </Descriptions.Item>
          {/* Kubernetes State — the raw k8s value (`Active`, `Complete`, `Succeeded`, `Suspended`). It is a status,
              not a categorical value: statuses are not drawn as chips, and a neutral chip on the
              label background (fill/fillAlt — adjacent steps of one palette) merged with the header cell in the light theme.
              The live status is `State` above ("dot + word"). */}
          <Descriptions.Item label="Kubernetes State">
            <Typography.Text type="secondary">{job.state_kube || '-'}</Typography.Text>
          </Descriptions.Item>
          <Descriptions.Item label="Started At">
            {job.started_at ? new Date(job.started_at).toLocaleString() : '-'}
          </Descriptions.Item>
          <Descriptions.Item label="Duration">
            {job.duration_text ?? '-'}
          </Descriptions.Item>
          <Descriptions.Item label="Pods">
            {job.parallelism ?? 1}
          </Descriptions.Item>
        </Descriptions>
      </Card>
    </div>
  );
}