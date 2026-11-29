import type { ApiError, Status } from "../api.ts";
import { formatDuration, formatTime } from "./format.ts";

export interface Description {
  title: string;
  text: string;
}

export const UNAVAILABLE: Description = {
  title: "Note is unavailable",
  text: "The link is wrong or incomplete, or the information about the note has already been deleted.",
};

/** For a note that has ended */
export function describeEnded(status: Status): Description {
  const at = status.endedAt === null ? "" : formatTime(status.endedAt);
  switch (status.state) {
    case "issued":
      return {
        title: "Already opened",
        text: (at && `Opened on ${at}. `) +
          "The server delivered the note once and cannot do it again. This does not prove that somebody intercepted it: " +
          "the recipient may have opened it, also on another device.",
      };
    case "expired":
      return { title: "Expired", text: at && `Expired on ${at}. The content has been deleted.` };
    case "revoked":
      return { title: "Revoked by the author", text: at && `Revoked on ${at}. The content has been deleted.` };
    case "closed":
      return { title: "Closed by the administrator", text: at && `Closed on ${at}. The content has been deleted.` };
    case "available":
      return { title: "Available", text: "" };
  }
}

/** For failures that leave the note as it was. */
export function describeFailure(error: ApiError): string {
  switch (error.code) {
    case "rate_limited":
      return error.retryAfter === null
        ? "Too many requests. Try again later."
        : `Too many requests. Try again in ${formatDuration(Math.max(1, error.retryAfter))}.`;
    case "temporarily_unavailable":
      return "The server cannot deliver the note right now. Try again later.";
    case "network":
      return "The server does not answer. Check the connection and try again.";
    default:
      return "The server gave an unexpected answer. Try again later.";
  }
}

/** Measures from the moment the status was received. The clock of the browser may be wrong. */
export class Countdown {
  private timer: ReturnType<typeof setInterval> | undefined;

  /** Calls onTick every second and onEnd once, after the server must consider the note expired. */
  start(status: Status, onTick: (remaining: number) => void, onEnd: () => void): void {
    this.stop();
    const total = status.expiresAt - status.serverTime;
    const wall = Date.now();
    const monotonic = performance.now();
    const tick = (): void => {
      // The monotonic clock may stand still while the device sleeps.
      const elapsed = Math.max(Date.now() - wall, performance.now() - monotonic) / 1000;
      // Both times are cut to seconds, so the real end may be up to a second later.
      if (elapsed >= total + 1) {
        this.stop();
        onEnd();
      } else {
        onTick(Math.max(0, total - elapsed));
      }
    };
    this.timer = setInterval(tick, 1000);
    onTick(total);
  }

  stop(): void {
    clearInterval(this.timer);
    this.timer = undefined;
  }
}
