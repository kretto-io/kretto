/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { CodeBlock } from './CodeBlock';

// CodeBlock renders diagnostic payloads without mangling them: objects become readable JSON,
// plain text is shown as is, and the caption stays below the mono block.
describe('CodeBlock', () => {
  it('pretty-prints objects as JSON', () => {
    const { container } = render(<CodeBlock value={{ action: 'image-scan', attempt: 2 }} />);

    expect(container.querySelector('pre')?.textContent).toContain('"action": "image-scan"');
    expect(container.querySelector('pre')?.textContent).toContain('"attempt": 2');
  });

  it('renders plain text as is', () => {
    const { container } = render(<CodeBlock value="*/5 * * * *" />);

    expect(container.querySelector('pre')?.textContent).toBe('*/5 * * * *');
  });

  it('uses the mono family and prints the caption below the block', () => {
    const { container } = render(<CodeBlock value={{}} caption="spec from ActionExecution" />);
    const block = container.querySelector('pre');

    // Mono — only for IDs/JSON/cron, so the family comes from the shared variable.
    expect(block?.classList.contains('app-mono')).toBe(true);
    expect(screen.getByText('spec from ActionExecution')).toBeTruthy();
  });
});
