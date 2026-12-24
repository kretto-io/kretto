import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Card, Form, Input, Button, Select } from 'antd';
import { ArrowLeftOutlined, SendOutlined } from '@ant-design/icons';
import { apiClient } from '../api/client';
import { errorToastText } from '../utils/errors';
import { showErrorToast, showInfoToast, showSuccessToast } from '../utils/toast';
import { PageHeader } from '../components/PageHeader';
import { useAsyncData } from '../hooks/useAsyncData';
import { useGoBack } from '../hooks/useGoBack';

export function CreateJob() {
  const navigate = useNavigate();
  const goBack = useGoBack('/jobs');
  const [loading, setLoading] = useState(false);

  // Job type is the Action name: the worker looks up the Action by it and moves the job to the DLQ if it does not exist
  // (internal/contracts.JobTask.Type → worker.GetAction). So the values come from the cluster,
  // not free input: a typo in the type would become a job that goes straight to the DLQ.
  const actionsQuery = useAsyncData((signal) => apiClient.getActions({ page_size: 100 }, signal), []);
  const actionOptions = (actionsQuery.data?.items ?? []).map((a) => ({ value: a.name, label: a.name }));
  const actionsLoading = actionsQuery.loading;

  const handleSubmit = async (values: {
    id: string;
    user_id: string;
    type: string;
    payload: string;
    meta: string;
  }) => {
    setLoading(true);
    try {
      let payload = undefined;
      let meta = undefined;

      if (values.payload) {
        try {
          payload = JSON.parse(values.payload);
        } catch {
          showErrorToast('Invalid JSON in Payload field');
          setLoading(false);
          return;
        }
      }

      if (values.meta) {
        try {
          meta = JSON.parse(values.meta);
        } catch {
          showErrorToast('Invalid JSON in Meta field');
          setLoading(false);
          return;
        }
      }

      const result = await apiClient.createJob({
        id: values.id,
        user_id: values.user_id,
        type: values.type,
        payload,
        meta,
      });

      // duplicate: the id was already accepted earlier — there will be no new execution, "created" would be misleading
      if (result.duplicate) {
        showInfoToast(`Job ${result.id} was already accepted earlier — no new execution was created`);
      } else {
        showSuccessToast(`Job created: ${result.id}`);
      }

      navigate('/jobs');
    } catch (err) {
      showErrorToast(errorToastText('Failed to create job', err));
    } finally {
      setLoading(false);
    }
  };

  return (
    <div>
      <PageHeader
        title="Create New Job"
        before={
          <Button icon={<ArrowLeftOutlined />} onClick={goBack}>
            Back to Jobs
          </Button>
        }
      />

      <Card style={{ maxWidth: 700 }}>
        <Form layout="vertical" onFinish={handleSubmit} size="large">
          <Form.Item
            name="type"
            label="Job Type"
            rules={[{ required: true, message: 'Job type is required' }]}
            extra="Action to run. Only actions registered in the cluster can be selected."
          >
            <Select
              placeholder="Select an action"
              options={actionOptions}
              loading={actionsLoading}
              showSearch
              // Filtering by input, but not creating a value: you can only choose from the list.
              optionFilterProp="label"
              notFoundContent={actionsLoading ? 'Loading actions…' : 'No actions found in the cluster'}
            />
          </Form.Item>

          <Form.Item
            name="id"
            label="Job ID"
            extra="Lowercase letters, digits and dashes (RFC 1123 label), 1-63 characters, must start and end with a letter or digit"
            rules={[
              { required: true, message: 'Job ID is required' },
              {
                pattern: /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/,
                message: 'Only lowercase letters, digits and dashes; must start and end with a letter or digit',
              },
              { max: 63, message: 'Job ID must be at most 63 characters' },
            ]}
          >
            <Input placeholder="Unique job identifier" maxLength={63} />
          </Form.Item>

          <Form.Item name="user_id" label="User ID (optional)">
            <Input placeholder="User identifier" />
          </Form.Item>

          <Form.Item
            name="payload"
            label="Payload (JSON)"
            help="Passed to the action as its single argument (args[0]) after JSON normalization. Leave empty to use the args configured in the Action."
          >
            <Input.TextArea rows={4} placeholder='{"key": "value"}' />
          </Form.Item>

          <Form.Item
            name="meta"
            label="Meta (JSON)"
            help="Stored with the task; not passed to the container."
          >
            <Input.TextArea rows={3} placeholder='{"key": "value"}' />
          </Form.Item>

          <Form.Item>
            <Button
              type="primary"
              htmlType="submit"
              icon={<SendOutlined />}
              loading={loading}
            >
              Create Job
            </Button>
          </Form.Item>
        </Form>
      </Card>
    </div>
  );
}