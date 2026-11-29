import { ApiError, type Status, getStatus, readNote } from "./api.ts";
import { type Bytes, encodeBase64url } from "./protocol/bytes.ts";
import type { NoteContent, NoteFile } from "./protocol/container.ts";
import { accessToken } from "./protocol/keys.ts";
import type { Link } from "./protocol/links.ts";
import { openNote } from "./protocol/note.ts";
import { byId, copy, guardPage, setProgress, setText, showMessage, showProgress, showView } from "./ui/dom.ts";
import { cleanFileName, formatBytes, formatDuration, formatTime } from "./ui/format.ts";
import { Countdown, UNAVAILABLE, describeEnded, describeFailure } from "./ui/status.ts";

const ASK = "The note cannot be delivered again. Ask the author to create a new note.";

export async function readPage(link: Link): Promise<void> {
  const id = encodeBase64url(link.id);
  const token = await accessToken("read", link.id, link.secret);
  const countdown = new Countdown();
  const readButton = byId("read", HTMLButtonElement);
  const remainingText = byId("read-remaining", HTMLElement);
  const readError = byId("read-error", HTMLElement);

  async function refresh(): Promise<void> {
    countdown.stop();
    let status: Status;
    try {
      status = await getStatus(id, token);
    } catch (error) {
      showStatusFailure(error, "");
      return;
    }
    showStatus(status, "");
  }

  function showStatusFailure(error: unknown, prefix: string): void {
    if (error instanceof ApiError && error.code === "unavailable") {
      showMessage(UNAVAILABLE.title, UNAVAILABLE.text);
      return;
    }
    showMessage("The status is unknown", prefix + describeFailure(error instanceof ApiError ? error : new ApiError("unexpected")), {
      label: "Check the status",
      run: () => void refresh(),
    });
  }

  function showStatus(status: Status, error: string): void {
    if (status.state !== "available") {
      const ended = describeEnded(status);
      showMessage(ended.title, ended.text);
      return;
    }
    const at = formatTime(status.expiresAt);
    countdown.start(status, (remaining) => {
      remainingText.textContent = `Expires in ${formatDuration(remaining)}, on ${at}.`;
    }, () => void refresh());
    showView("view-read");
    setText(readError, error);
    readButton.disabled = false;
  }

  async function read(): Promise<void> {
    countdown.stop();
    guardPage(true);
    showProgress("Receiving the note…", "Keep this page open. The note cannot be delivered again.");
    let container: Bytes;
    try {
      container = await readNote(id, token, setProgress);
    } catch (error) {
      guardPage(false);
      await showReadFailure(error);
      return;
    }
    let content: NoteContent;
    try {
      showProgress("Decrypting the note…", "");
      content = await openNote(link, container);
    } catch {
      guardPage(false);
      showMessage("The note cannot be decrypted", `The delivered content is damaged or not supported. ${ASK}`);
      return;
    }
    showContent(content);
  }

  async function showReadFailure(error: unknown): Promise<void> {
    const code = error instanceof ApiError ? error.code : "unexpected";
    if (error instanceof ApiError && error.status?.state === "issued") {
      // Browsers repeat a request themselves when a connection they reuse breaks before the answer.
      // Then the first one has opened the note.
      showMessage("Already opened", `${describeEnded(error.status).text} If the connection broke just now, the content is lost. ${ASK}`);
    } else if (error instanceof ApiError && error.status) {
      showStatus(error.status, "");
    } else if (code === "unavailable") {
      showMessage(UNAVAILABLE.title, UNAVAILABLE.text);
    } else if (code === "interrupted") {
      showMessage("The note is lost", `The connection broke while the note was being delivered. ${ASK}`);
    } else if (error instanceof ApiError && (code === "rate_limited" || code === "temporarily_unavailable" || code === "invalid_request")) {
      await afterFailedRead(`${describeFailure(error)} The note was not opened.`);
    } else {
      // The server may have issued the note. Only the status tells.
      showProgress("Checking what happened…", "The connection failed.");
      await afterFailedRead("The connection failed, but the note is still available. You can try again.");
    }
  }

  async function afterFailedRead(message: string): Promise<void> {
    let status: Status;
    try {
      status = await getStatus(id, token);
    } catch (error) {
      showStatusFailure(error, "The note may have been opened by the failed attempt. ");
      return;
    }
    if (status.state === "issued") {
      showMessage("Already opened", `The connection failed while the note was being opened. ${ASK}`);
    } else {
      showStatus(status, message);
    }
  }

  readButton.addEventListener("click", () => {
    if (!readButton.disabled) {
      readButton.disabled = true;
      void read();
    }
  });
  await refresh();
}

function showContent(content: NoteContent): void {
  const text = byId("content-text", HTMLElement);
  text.textContent = content.text;
  byId("content-text-part", HTMLElement).hidden = content.text === "";
  byId("content-copy", HTMLButtonElement).onclick = (event) => {
    void copy(event.currentTarget as HTMLButtonElement, content.text, text);
  };
  byId("content-files-part", HTMLElement).hidden = content.files.length === 0;
  byId("content-files", HTMLUListElement).replaceChildren(...content.files.map(fileItem));
  // The page is the only place that has the content.
  guardPage(true);
  showView("view-content");
}

/**
 * The type keeps browsers from showing the file: a document of a blob: address would run with
 * the origin of this page. The address lives as long as the page, so a download can be repeated.
 */
function fileItem(file: NoteFile): HTMLLIElement {
  const name = document.createElement("bdi");
  name.textContent = cleanFileName(file.name);
  const size = document.createElement("span");
  size.className = "muted";
  size.textContent = formatBytes(file.data.length);
  const link = document.createElement("a");
  link.className = "button";
  link.textContent = "Download";
  link.setAttribute("aria-label", `Download ${name.textContent}`);
  link.download = name.textContent;
  link.href = URL.createObjectURL(new Blob([file.data as Bytes], { type: "application/octet-stream" }));
  const item = document.createElement("li");
  item.append(name, size, link);
  return item;
}
