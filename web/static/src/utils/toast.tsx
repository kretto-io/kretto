import type { ReactNode } from 'react';
import { message } from 'antd';
import { CloseOutlined } from '@ant-design/icons';

/**
 * How many seconds a toast stays on screen. The default 3 s is not enough to read an error reason
 * (for example, Redis is unavailable); action results and warnings stay longer so the operator can
 * see them. The cross closes it earlier.
 */
export const ERROR_TOAST_DURATION_SECONDS = 10;
export const WARNING_TOAST_DURATION_SECONDS = 10;
export const SUCCESS_TOAST_DURATION_SECONDS = 6;
export const INFO_TOAST_DURATION_SECONDS = 6;

let nextKey = 0;

type ToastType = 'error' | 'warning' | 'success' | 'info';

/**
 * A toast with a manual close: longer than usual and with a cross. One helper for all pages so the
 * duration and the way to close are the same.
 *
 * `key` is needed so the cross closes exactly this toast: `message.destroy()` without a key would
 * remove every message, including foreign ones (for example, a neighbouring "Job deleted").
 */
function showToast(type: ToastType, content: ReactNode, durationSeconds: number): void {
  const key = `${type}-toast-${(nextKey += 1)}`;

  message.open({
    type,
    key,
    duration: durationSeconds,
    content: (
      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
        <span>{content}</span>
        <button
          type="button"
          aria-label="Close"
          onClick={(event) => {
            event.stopPropagation();
            message.destroy(key);
          }}
          style={{
            display: 'inline-flex',
            alignItems: 'center',
            padding: 0,
            border: 0,
            background: 'transparent',
            color: 'inherit',
            cursor: 'pointer',
          }}
        >
          <CloseOutlined />
        </button>
      </span>
    ),
  });
}

export function showErrorToast(content: string): void {
  showToast('error', content, ERROR_TOAST_DURATION_SECONDS);
}

export function showWarningToast(content: string): void {
  showToast('warning', content, WARNING_TOAST_DURATION_SECONDS);
}

export function showSuccessToast(content: ReactNode): void {
  showToast('success', content, SUCCESS_TOAST_DURATION_SECONDS);
}

export function showInfoToast(content: string): void {
  showToast('info', content, INFO_TOAST_DURATION_SECONDS);
}
