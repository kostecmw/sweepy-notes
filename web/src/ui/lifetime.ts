/** 9999-12-31T23:59:59Z, the last moment the server accepts */
const MAX_EXPIRY = 253_402_300_799;

/** In the order of the select element */
export const units = [["seconds", 1], ["minutes", 60], ["hours", 3600], ["days", 86_400]] as const;

/** The largest unit that gives a whole number */
export function splitLifetime(seconds: number): { value: number; unit: number } {
  const unit = [...units].reverse().find(([, size]) => seconds % size === 0)?.[1] ?? 1;
  return { value: seconds / unit, unit };
}

/**
 * Returns seconds, or a message for the user. The server checks the end of the range by its own
 * clock; the check here only spares an upload that would be refused.
 */
export function parseLifetime(text: string, unit: number, now: number): number | string {
  const digits = text.trim();
  if (!/^[0-9]+$/.test(digits) || /^0+$/.test(digits)) {
    return "Enter a whole number, 1 or more.";
  }
  const seconds = Number(digits) * unit;
  if (now + seconds > MAX_EXPIRY) {
    return "This lifetime is too long: the note must expire before the year 10000.";
  }
  return seconds;
}
