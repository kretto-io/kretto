import { Typography } from 'antd';
import { FieldTimeOutlined } from '@ant-design/icons';

const { Text } = Typography;

interface LastUpdatedProps {
  value: Date | null;
}

export function LastUpdated({ value }: LastUpdatedProps) {
  // nowrap: time is an indivisible label; otherwise it breaks across characters in a narrow header.
  return (
    <Text type="secondary" style={{ fontSize: 12, whiteSpace: 'nowrap' }}>
      <FieldTimeOutlined /> Last updated: {value ? value.toLocaleString() : '-'}
    </Text>
  );
}