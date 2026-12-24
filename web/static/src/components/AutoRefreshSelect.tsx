import { Select, Tooltip } from 'antd';
import { SyncOutlined } from '@ant-design/icons';
import { AUTO_REFRESH_OPTIONS } from '../hooks/useAutoRefresh';

interface AutoRefreshSelectProps {
  value: number;
  onChange: (value: number) => void;
}

export function AutoRefreshSelect({ value, onChange }: AutoRefreshSelectProps) {
  return (
    <Tooltip title="Auto-refresh interval">
      <Select
        value={value}
        onChange={onChange}
        options={AUTO_REFRESH_OPTIONS}
        style={{ width: 90 }}
        suffixIcon={<SyncOutlined />}
        aria-label="Auto-refresh interval"
      />
    </Tooltip>
  );
}