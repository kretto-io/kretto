import { Space, Typography, theme as antdTheme } from 'antd';
import type { ReactNode } from 'react';

const { Text, Title } = Typography;

interface PageHeaderProps {
  /** The screen title. Size — 15/600, like the Card title and the table header. */
  title: ReactNode;
  /** Explanation to the right of the title: record count, "newest first", refresh time. */
  subtitle?: ReactNode;
  /** Actions on the right: filters, Refresh, Create job. */
  extra?: ReactNode;
  /** An element to the left of the title: "Back" on detail screens. */
  before?: ReactNode;
}

/**
 * The screen header: title + subtitle + actions. One component for all pages instead of
 * a repeated inline block `<div style={{display:'flex'}}><Title level={3}/>…` — so
 * the title stops being "whatever happened" and gets its size from the typography.
 *
 * The action strip order is the same on every page: load time (`LastUpdated`), then
 * filters, then auto-refresh and actions — otherwise "Last updated" has to be looked for.
 */
export function PageHeader({ title, subtitle, extra, before }: PageHeaderProps) {
  const { token } = antdTheme.useToken();

  return (
    <div
      style={{
        display: 'flex',
        alignItems: 'center',
        gap: 14,
        flexWrap: 'wrap',
        marginBottom: token.marginMD,
      }}
    >
      {before}
      {/* The screen title stays a semantic heading (h5): that is how both screen readers and tests find it. */}
      <Title level={5} style={{ margin: 0, fontSize: 15, fontWeight: 600 }}>
        {title}
      </Title>
      {subtitle && (
        <Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
          {subtitle}
        </Text>
      )}
      <div style={{ flex: 1 }} />
      {extra && (
        // The action strip — `.app-page-actions` (global.css): a flex item shrinks to min-content
        // by default, and `Last updated: …` began breaking across characters. Here items do not
        // shrink but wrap whole, so readability holds at any width.
        <Space size={8} wrap className="app-page-actions">
          {extra}
        </Space>
      )}
    </div>
  );
}
