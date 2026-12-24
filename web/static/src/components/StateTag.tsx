import { Typography, Space, theme as antdTheme } from 'antd';
import { getRoleColors, stateRole } from '../theme/status';

const { Text } = Typography;

/**
 * Status: dot + word. Replaces `Tag` chips for statuses —
 * their colour and shape carry different semantics, while here the colour reads as the role
 * and the word as the state. Motion only for the `run` role (the dot "breathing").
 */
export function StateTag({ state }: { state: string }) {
  const { token } = antdTheme.useToken();
  const role = stateRole(state);
  const color = getRoleColors(token)[role];

  return (
    <Space size={8} align="center" style={{ whiteSpace: 'nowrap' }}>
      <span
        className={role === 'run' ? 'app-dot app-dot--run' : 'app-dot'}
        style={{ background: color.dot }}
      />
      <Text style={{ color: color.text }}>{state || '-'}</Text>
    </Space>
  );
}
