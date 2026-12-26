import '@ant-design/v5-patch-for-react-19';
import '@testing-library/jest-dom/vitest';
import { beforeAll, afterEach, afterAll } from 'vitest';
import { act, createElement } from 'react';
import { cleanup, configure } from '@testing-library/react';
import { ConfigProvider, message, notification, Modal } from 'antd';
import { server } from './mocks/server';

// antd mounts dropdowns/modals through portals and animations: the default 1000 ms
// asyncUtilTimeout is not always enough under coverage instrumentation (a flake in
// CronJobs > calls runCronJob…: "Unable to find role=button /Yes/").
configure({ asyncUtilTimeout: 5000 });

// Disable antd motion for the static portals (message/notification/Modal). rc-motion's leave
// animation never finishes in jsdom, so its state updates arrive after the test, outside
// `act()`, and React logs "An update to CSSMotion ...". Static roots ignore a test's
// ConfigProvider, so the theme is applied through the global holderRender.
ConfigProvider.config({
  holderRender: (children) =>
    createElement(ConfigProvider, { theme: { token: { motion: false } } }, children),
});

beforeAll(() => server.listen({ onUnhandledFrame: 'error' }));
afterEach(async () => {
  server.resetHandlers();

  // Unmount React trees created via @testing-library `render` (auto-cleanup is on
  // because `globals: true`; the explicit call is idempotent and makes intent clear).
  cleanup();

  // Tear down antd's *static* portals. `message`/`notification`/`Modal` render
  // into their own React roots outside the render container, so `cleanup()` does
  // not touch them. If left mounted, their motion timers / React scheduler work
  // can fire after jsdom is torn down, throwing
  // "ReferenceError: window is not defined" (a flaky unhandled error that fails
  // the run even though every test passed).
  //
  // The roots are React trees: destroying them outside `act()` makes React warn
  // "An update to Root inside a test was not wrapped in act(...)" in every test
  // of every file, even those that never render antd.
  await act(async () => {
    message.destroy();
    notification.destroy();
    Modal.destroyAll();
  });
});
afterAll(() => server.close());

// Flush pending React scheduler work before jsdom teardown. React 19's scheduler
// uses setImmediate in Node, and a queued passive-effect flush (react-dom reads
// `window.event`) can fire after vitest removes `window`, causing
// `ReferenceError: window is not defined` during teardown. Drain many event-loop
// turns so any cascading scheduler work completes before the environment is
// destroyed.
const nodeSetImmediate = (globalThis as { setImmediate?: (cb: () => void) => void }).setImmediate;

afterAll(async () => {
  const flushTurn = () =>
    new Promise<void>((resolve) => {
      if (nodeSetImmediate) {
        // One iteration waits for both the check phase (setImmediate — React's scheduler) and
        // the timers phase (setTimeout): a cascade of effects may add new tasks.
        nodeSetImmediate(() => setTimeout(resolve, 0));
      } else {
        setTimeout(resolve, 0);
      }
    });

  // 25 turns comfortably cover any cascade of passive-effect flushes.
  for (let i = 0; i < 25; i++) {
    await flushTurn();
  }

  // Additionally drain animation frames: rc-motion (antd) schedules frames
  // through rAF (~16 ms in jsdom), while `flushTurn` waits only for the check and timers phases.
  // Without this a deferred frame may fire after jsdom has been destroyed.
  for (let i = 0; i < 5; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 20));
  }
});

// Mock window.matchMedia for Ant Design responsive observer
Object.defineProperty(window, 'matchMedia', {
  writable: true,
  value: (query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  }),
});

// Mock getComputedStyle for Ant Design (suppress jsdom pseudo-element warning)
const originalGetComputedStyle = window.getComputedStyle;
window.getComputedStyle = (elt: Element, pseudoElt?: string | null) => {
  if (pseudoElt) {
    return {} as CSSStyleDeclaration;
  }
  const style = originalGetComputedStyle(elt);
  if (!style) return {} as CSSStyleDeclaration;
  return style;
};
