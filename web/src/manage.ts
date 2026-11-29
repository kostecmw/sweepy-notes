import { ApiError, type Status, getStatus, revoke } from "./api.ts";
import { encodeBase64url } from "./protocol/bytes.ts";
import { accessToken } from "./protocol/keys.ts";
import type { Link } from "./protocol/links.ts";
import { byId, setText, showMessage, showView } from "./ui/dom.ts";
import { formatDuration, formatTime } from "./ui/format.ts";
import { Countdown, UNAVAILABLE, describeEnded, describeFailure } from "./ui/status.ts";

export async function managePage(link: Link): Promise<void> {
  const id = encodeBase64url(link.id);
  const token = await accessToken("manage", link.id, link.secret);
  const countdown = new Countdown();
  const title = byId("manage-title", HTMLElement);
  const detail = byId("manage-text", HTMLElement);
  const error = byId("manage-error", HTMLElement);
  const actions = byId("manage-actions", HTMLElement);
  const confirmation = byId("manage-confirm", HTMLElement);
  const askButton = byId("manage-revoke", HTMLButtonElement);
  const refreshButton = byId("manage-refresh", HTMLButtonElement);
  const yesButton = byId("manage-yes", HTMLButtonElement);
  const noButton = byId("manage-no", HTMLButtonElement);

  function showStatus(status: Status, message: string): void {
    const available = status.state === "available";
    const at = formatTime(status.expiresAt);
    const { title: name, text } = describeEnded(status);
    title.textContent = name;
    if (available) {
      countdown.start(status, (remaining) => {
        setText(detail, `The note has not been opened. Expires in ${formatDuration(remaining)}, on ${at}.`);
      }, () => void run(getStatus, ""));
    } else {
      countdown.stop();
      setText(detail, text);
    }
    askButton.hidden = !available;
    ask(false);
    setText(error, message);
    showView("view-manage");
  }

  function ask(on: boolean): void {
    confirmation.hidden = !on;
    actions.hidden = on;
  }

  /** Both operations are safe to repeat. */
  async function run(operation: typeof getStatus, endedMessage: string): Promise<void> {
    countdown.stop();
    const buttons = [askButton, refreshButton, yesButton, noButton];
    for (const button of buttons) {
      button.disabled = true;
    }
    try {
      showStatus(await operation(id, token), "");
    } catch (e) {
      const failure = e instanceof ApiError ? e : new ApiError("unexpected");
      if (failure.status) {
        showStatus(failure.status, endedMessage);
      } else if (failure.code === "unavailable") {
        showMessage(UNAVAILABLE.title, UNAVAILABLE.text);
      } else {
        // After a failed revocation the state is unknown too.
        showMessage("The status is unknown", describeFailure(failure), { label: "Check the status", run: () => void run(getStatus, "") });
      }
    } finally {
      for (const button of buttons) {
        button.disabled = false;
      }
    }
  }

  refreshButton.addEventListener("click", () => void run(getStatus, ""));
  askButton.addEventListener("click", () => {
    ask(true);
    noButton.focus();
  });
  noButton.addEventListener("click", () => {
    ask(false);
    askButton.focus();
  });
  yesButton.addEventListener("click", () => void run(revoke, "The note could not be revoked: it had already ended."));
  await run(getStatus, "");
}
