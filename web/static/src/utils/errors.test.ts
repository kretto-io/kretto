import { describe, expect, it } from 'vitest';
import { errorToastText } from './errors';

// errorToastText turns an API error into a one-line toast: action plus a short message,
// whitespace collapsed, long server text truncated to 160 characters with an ellipsis, and
// non-Error values still rendered.
describe('errorToastText', () => {
  it('returns action only when the error has no message', () => {
    expect(errorToastText('Failed to load jobs', new Error(''))).toBe('Failed to load jobs');
    expect(errorToastText('Failed to load jobs', undefined)).toBe('Failed to load jobs');
  });

  it('appends a short error message', () => {
    expect(errorToastText('Failed to load jobs', new Error('Redis is unavailable'))).toBe(
      'Failed to load jobs: Redis is unavailable'
    );
  });

  it('collapses whitespace and newlines into a single line', () => {
    expect(errorToastText('Failed to create job', new Error('bad thing\n  happened\there'))).toBe(
      'Failed to create job: bad thing happened here'
    );
  });

  it('truncates long server messages', () => {
    const text = errorToastText('Failed to load', new Error('x'.repeat(400)));

    // 160 characters of digest + ellipsis + action prefix
    expect(text).toBe(`Failed to load: ${'x'.repeat(160)}…`);
    expect(text.length).toBe('Failed to load: '.length + 160 + 1);
  });

  it('supports non-Error values', () => {
    expect(errorToastText('Failed to load', 'boom')).toBe('Failed to load: boom');
  });
});
