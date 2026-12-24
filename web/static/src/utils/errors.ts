/** Maximum length of the server text in a toast: messages can be long and contain
 * internal details (addresses, resource names). The full text stays in the logs. */
const MAX_DETAILS_LENGTH = 160;

/** A one-line digest of an error: collapsed whitespace, truncated to the limit. */
function errorDetails(err: unknown): string {
  const raw = err instanceof Error ? err.message : String(err ?? '');
  const message = raw.replace(/\s+/g, ' ').trim();

  return message.length > MAX_DETAILS_LENGTH ? `${message.slice(0, MAX_DETAILS_LENGTH)}…` : message;
}

/**
 * The error toast text: a short action + a digest of the message.
 * Raw err.message is not put into the toast: server texts are long and reveal internal details.
 */
export function errorToastText(action: string, err: unknown): string {
  const details = errorDetails(err);

  return details ? `${action}: ${details}` : action;
}
