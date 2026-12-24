import { useEffect, useRef, useState } from 'react';
import { Tooltip, Typography } from 'antd';
import { CheckOutlined, CopyOutlined } from '@ant-design/icons';

interface CopyableIdProps {
  /** Queue record id from the payload; may be missing */
  id: unknown;
}

/** How long the "copied" check mark stays, ms (same as AntD copyable) */
const COPIED_FEEDBACK_MS = 3000;

/**
 * Queue record id in the queue tables (Queue Jobs, DLQ, Delayed): a mono `code` truncated to the
 * column width, with the copy button on the same line.
 *
 * Copy goes through `navigator.clipboard.writeText` (Clipboard API), not AntD `Text copyable`:
 * the latter copies via the deprecated `document.execCommand` (`copy-to-clipboard`).
 * The full id is copied, not the truncated fragment visible in the cell. `code` is a plain element
 * (not the `code` prop of Typography); the layout lives in the `app-copy-id` class in
 * `styles/global.css`.
 */
export function CopyableId({ id }: CopyableIdProps) {
  const copyText = String(id ?? '');
  const display = String(id ?? '-');
  const [copied, setCopied] = useState(false);
  const resetTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (resetTimer.current) {
        clearTimeout(resetTimer.current);
      }
    };
  }, []);

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(copyText);
    } catch {
      // Clipboard is unavailable (not a secure context or blocked by the browser) — no success check mark
      return;
    }

    setCopied(true);

    if (resetTimer.current) {
      clearTimeout(resetTimer.current);
    }
    resetTimer.current = setTimeout(() => setCopied(false), COPIED_FEEDBACK_MS);
  };

  return (
    <Typography.Text className="app-copy-id" style={{ fontSize: 12 }}>
      <code title={copyText}>{display}</code>
      <Tooltip title={copied ? 'Copied' : 'Copy'}>
        <button
          type="button"
          className="app-copy-id__copy"
          aria-label={copied ? 'Copied' : 'Copy'}
          onClick={handleCopy}
        >
          {copied ? <CheckOutlined /> : <CopyOutlined />}
        </button>
      </Tooltip>
    </Typography.Text>
  );
}
