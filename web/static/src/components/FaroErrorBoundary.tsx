import { Component } from 'react';
import type { ErrorInfo, ReactNode } from 'react';

interface Props {
  children: ReactNode;
}

interface State {
  hasError: boolean;
}

/**
 * A replacement for `FaroErrorBoundary` from `@grafana/faro-react` without the SDK in the initial bundle.
 *
 * Behaviour matches the previous one: no fallback was passed, so the SDK component
 * rendered `null` on error; the error went to Faro via `faro.api.pushError`.
 * The only difference — the SDK is loaded dynamically at error time (~225 KB are not paid
 * on page load), not through a static import in `main.tsx`.
 */
export class FaroErrorBoundary extends Component<Props, State> {
  state: State = { hasError: false };

  static getDerivedStateFromError(): State {
    return { hasError: true };
  }

  componentDidCatch(error: Error, info: ErrorInfo): void {
    void import('@grafana/faro-web-sdk')
      .then(({ faro }) => {
        if (!faro?.api) {
          return;
        }

        // Faro marks a boundary error with a distinct name and replaces the stack with componentStack
        // (the same logic the SDK component had for React ≥17).
        const reported = new Error(error.message);
        reported.name = `React ErrorBoundary ${error.name}`;
        if (info.componentStack) {
          reported.stack = info.componentStack;
        }

        faro.api.pushError(reported);
      })
      .catch(() => {
        // Telemetry must not affect the UI: if the SDK chunk failed to load, stay silent.
      });
  }

  render(): ReactNode {
    return this.state.hasError ? null : this.props.children;
  }
}
