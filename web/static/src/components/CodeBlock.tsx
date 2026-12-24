import { Typography, theme as antdTheme } from 'antd';

const { Text } = Typography;

interface CodeBlockProps {
  /** Data or ready text. An object is printed as indented JSON. */
  value: unknown;
  /** Height limit, px: a long spec scrolls instead of stretching the screen. */
  maxHeight?: number;
  /** A caption under the block: where the data comes from, what the fragment is. */
  caption?: React.ReactNode;
}

/**
 * A mono text block: JSON, cron expressions, raw specs. AntD has no dedicated component,
 * so the body is `colorFillTertiary` + radius 6, and the family is `--app-mono`
 * (mono only for IDs/JSON/cron and never for prose).
 */
export function CodeBlock({ value, maxHeight = 330, caption }: CodeBlockProps) {
  const { token } = antdTheme.useToken();
  const text = typeof value === 'string' ? value : JSON.stringify(value, null, 2);

  return (
    <>
      <pre
        className="app-mono"
        style={{
          margin: 0,
          padding: '15px 16px',
          maxHeight,
          overflow: 'auto',
          background: token.colorFillTertiary,
          borderRadius: token.borderRadius,
          fontSize: 12,
          lineHeight: 1.7,
          color: token.colorTextSecondary,
        }}
      >
        {text}
      </pre>
      {caption && (
        <Text style={{ fontSize: 11.5, display: 'block', marginTop: 10, color: token.colorTextTertiary }}>
          {caption}
        </Text>
      )}
    </>
  );
}
