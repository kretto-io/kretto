import type { MouseEvent } from 'react';

/**
 * A table row click is a mouse convenience, not a replacement for a link.
 *
 * Accessibility is provided by the link in the key cell (`EntityLink`), so `<tr>` has neither
 * `tabIndex` nor `role`: otherwise the same navigation would give two tab stops and be
 * announced twice by a screen reader.
 *
 * A click on an interactive element inside the row is not a row click: otherwise pressing "⋯",
 * copying an ID or following a link would navigate twice or to the wrong place.
 */
const INTERACTIVE_SELECTOR = [
  'a',
  'button',
  'input',
  'label',
  'select',
  'textarea',
  '[contenteditable="true"]',
  '[role="menuitem"]',
  '.ant-checkbox-wrapper',
  '.ant-table-selection-column',
  '.ant-table-row-expand-icon',
  // antd floating layers: by default (getPopupContainer → parentNode) the Dropdown menu
  // renders inside the row cell, and a click on an item bubbles up to <tr> — without this
  // the list would navigate to the card. Modals/selects/popovers — for the future.
  '.ant-dropdown',
  '.ant-select-dropdown',
  '.ant-picker-dropdown',
  '.ant-popover',
  '.ant-tooltip',
  '.ant-modal-root',
].join(', ');

/**
 * Props for AntD `Table.onRow`.
 *
 * @param to detail screen path; empty — the row is not clickable (no navigation target)
 * @param navigate navigation function (`useNavigate()`)
 */
export function rowClickProps(to: string | undefined, navigate: (path: string) => void) {
  if (!to) return {};

  return {
    onClick: (event: MouseEvent<HTMLElement>) => {
      const target = event.target;

      if (target instanceof Element && target.closest(INTERACTIVE_SELECTOR)) return;

      navigate(to);
    },
    style: { cursor: 'pointer' as const },
  };
}
