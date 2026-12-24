import { Button, Dropdown, Space, theme as antdTheme } from 'antd';
import { SyncOutlined, DownOutlined } from '@ant-design/icons';
import { AUTO_REFRESH_OPTIONS } from '../hooks/useAutoRefresh';

interface AutoRefreshButtonProps {
  value: number;
  onChange: (value: number) => void;
  onRefresh: () => void;
  loading?: boolean;
}

export function AutoRefreshButton({ value, onChange, onRefresh, loading }: AutoRefreshButtonProps) {
  const { token } = antdTheme.useToken();
  const selected = AUTO_REFRESH_OPTIONS.find((option) => option.value === value);
  const intervalLabel = value === 0 ? '' : selected?.label ?? '';

  const items = AUTO_REFRESH_OPTIONS.map((option) => ({
    key: String(option.value),
    label: option.label,
  }));

  return (
    <Space.Compact>
      <Button icon={<SyncOutlined />} loading={loading} onClick={onRefresh}>
        Refresh
      </Button>
      {intervalLabel && (
        // A static segment of the group. Deliberately not `disabled`: AntD paints a disabled button
        // with `colorTextDisabled` on `colorBgContainerDisabled`, and the selected interval "merged"
        // with the background. Here it is a label on the surface — no focus and no mouse reaction.
        <Button
          style={{ pointerEvents: 'none', color: token.colorText }}
          tabIndex={-1}
          aria-label={`Auto-refresh interval: ${intervalLabel}`}
        >
          {intervalLabel}
        </Button>
      )}
      <Dropdown
        trigger={['click']}
        menu={{
          items,
          selectable: true,
          selectedKeys: [String(value)],
          onClick: ({ key }) => onChange(Number(key)),
        }}
      >
        <Button icon={<DownOutlined />} aria-label="Open refresh options" />
      </Dropdown>
    </Space.Compact>
  );
}