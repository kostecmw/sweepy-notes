const KIB = 1024;

export function formatBytes(size: number): string {
  if (size < KIB) {
    return size === 1 ? "1 byte" : `${size} bytes`;
  }
  return size < KIB * KIB ? `${round(size / KIB)} KiB` : `${round(size / KIB / KIB)} MiB`;
}

function round(value: number): string {
  return String(Math.round(value * 10) / 10);
}

const units = [["day", 86_400], ["hour", 3600], ["minute", 60], ["second", 1]] as const;

/** The two largest units are enough to decide whether to hurry. */
export function formatDuration(seconds: number): string {
  const rest = Math.floor(seconds);
  if (rest < 1) {
    return "less than a second";
  }
  const first = units.findIndex(([, size]) => rest >= size);
  const [name, size] = units[first] ?? units[3];
  const parts = [plural(Math.floor(rest / size), name)];
  const next = units[first + 1];
  const left = next ? Math.floor((rest % size) / next[1]) : 0;
  if (next && left > 0) {
    parts.push(plural(left, next[0]));
  }
  return parts.join(" ");
}

function plural(count: number, name: string): string {
  return `${count} ${name}${count === 1 ? "" : "s"}`;
}

/** In the time zone of the browser */
export function formatTime(unixSeconds: number): string {
  return new Intl.DateTimeFormat("en", { dateStyle: "medium", timeStyle: "medium" }).format(new Date(unixSeconds * 1000));
}

/**
 * Makes a name of a file safe to show and to suggest for a download. Invisible characters are
 * removed, because they can hide the real extension; \p{Cf} includes the bidirectional ones.
 */
export function cleanFileName(name: string): string {
  const clean = name
    .replace(/[\p{Cc}\p{Cf}\p{Cs}\p{Co}\p{Zl}\p{Zp}͏ᅟᅠㅤﾠ]/gu, "")
    .replace(/[/\\:*?"<>|]/g, "_")
    .replace(/\p{Zs}+/gu, " ")
    .replace(/^ +|[ .]+$/g, "");
  if (clean === "") {
    return "file";
  }
  // Device names of Windows
  return /^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)/i.test(clean) ? `_${clean}` : clean;
}
