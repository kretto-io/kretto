import { Empty, Space, Typography } from 'antd';
import type { ReactNode } from 'react';

const { Text } = Typography;

interface EmptyStateProps {
  /** What happened: "No jobs in this window". One line, no "stamps". */
  title?: ReactNode;
  /** Explanation under the title: what to check, where to look. */
  description?: ReactNode;
  /** An action under the explanation: reset filters, create a job. */
  action?: ReactNode;
}

/**
 * The empty state of tables and blocks: `Empty` with a simplified drawing plus
 * one line of explanation and, if needed, an action. No illustrations and no exclamation marks.
 */
export function EmptyState({ title, description, action }: EmptyStateProps) {
  return (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={false} style={{ padding: '52px 0' }}>
      <Space direction="vertical" size={7} style={{ display: 'flex', alignItems: 'center' }}>
        {title && <Text style={{ fontSize: 13.5 }}>{title}</Text>}
        {description && (
          <Text type="secondary" style={{ fontSize: 12 }}>
            {description}
          </Text>
        )}
        {action}
      </Space>
    </Empty>
  );
}
