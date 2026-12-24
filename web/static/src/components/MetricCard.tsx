import { Card, Statistic, theme as antdTheme } from 'antd';
import { Link } from 'react-router-dom';
import { getRoleColors } from '../theme/status';
import type { StateRole } from '../theme/status';

interface MetricCardProps {
  /** Metric label: "running", "failed" — sentence case, no "stamps". */
  label: string;
  /** Value: a number or a string (counter, time) — like `Statistic`. */
  value: string | number;
  /** The dot role. The figure colour is neutral — the role is read from the dot, not the whole block. */
  tone?: StateRole;
  /**
   * Where the label leads: a click opens the section with the matching filter. The value itself
   * stays informational, so only the label is a link.
   */
  labelHref?: string;
}

/**
 * A KPI tile: a label with the role dot on top, a large value below (the `Statistic` idiom).
 * The value is 28px/500 neutral: colour is a status sign, so the whole figure must not be
 * painted with the accent.
 */
export function MetricCard({ label, value, tone = 'idle', labelHref }: MetricCardProps) {
  const { token } = antdTheme.useToken();
  const color = getRoleColors(token)[tone];

  return (
    <Card>
      <Statistic
        title={
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
            <span
              className={tone === 'run' ? 'app-dot app-dot--run' : 'app-dot'}
              style={{ background: color.dot }}
            />
            {labelHref ? (
              <Link to={labelHref} className="app-metric-link">
                {label}
              </Link>
            ) : (
              label
            )}
          </span>
        }
        value={value}
      />
    </Card>
  );
}
