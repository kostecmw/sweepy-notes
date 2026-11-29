import { ApiError, type Config, type Status, createNote, getConfig } from "./api.ts";
import { encryptionProblem, environmentProblem } from "./environment.ts";
import { type Bytes, encodeUtf8 } from "./protocol/bytes.ts";
import { MAX_FILES, MAX_FILES_SIZE, MAX_NAME_SIZE, MAX_TEXT_SIZE, checkLimits } from "./protocol/container.ts";
import { ProtocolError } from "./protocol/errors.ts";
import { buildLink } from "./protocol/links.ts";
import { type SealedNote, sealNote } from "./protocol/note.ts";
import { byId, copy, guardPage, setProgress, setText, showMessage, showProgress, showView } from "./ui/dom.ts";
import { cleanFileName, formatBytes, formatDuration, formatTime } from "./ui/format.ts";
import { parseLifetime, splitLifetime, units } from "./ui/lifetime.ts";
import { Countdown, describeFailure } from "./ui/status.ts";

const form = byId("form", HTMLFormElement);
const text = byId("text", HTMLTextAreaElement);
const textSize = byId("text-size", HTMLElement);
const picker = byId("files", HTMLInputElement);
const addFiles = byId("files-add", HTMLButtonElement);
const more = byId("more", HTMLButtonElement);
const extras = byId("extras", HTMLElement);
const summary = byId("more-summary", HTMLElement);
const fileList = byId("file-list", HTMLUListElement);
const fileTotal = byId("file-total", HTMLElement);
const lifetime = byId("lifetime", HTMLInputElement);
const unit = byId("lifetime-unit", HTMLSelectElement);
const formError = byId("form-error", HTMLElement);
const readLink = byId("read-link", HTMLInputElement);
const manageLink = byId("manage-link", HTMLInputElement);
const openManage = byId("manage-open", HTMLAnchorElement);
const expiry = byId("links-expiry", HTMLElement);

let config: Config;
let files: File[] = [];
const countdown = new Countdown();

async function start(): Promise<void> {
  const problem = environmentProblem(window) ?? (await encryptionProblem());
  if (problem) {
    showMessage("Notes cannot be created here", problem);
    return;
  }
  try {
    config = await getConfig();
  } catch (error) {
    showMessage("Sweepy Notes is not available", describeCreateFailure(error), { label: "Try again", run: () => void start() });
    return;
  }
  unit.replaceChildren(...units.map(([name, size]) => new Option(name, String(size))));
  showView("view-landing");
}

function newNote(): void {
  form.reset();
  text.value = "";
  files = [];
  const initial = splitLifetime(config.defaultTTL);
  lifetime.value = String(initial.value);
  unit.value = String(initial.unit);
  readLink.value = manageLink.value = "";
  openManage.removeAttribute("href");
  countdown.stop();
  guardPage(false);
  showTextSize();
  showFiles();
  unfold(false);
  showForm("");
}

/** Files and the lifetime are folded until they are needed. */
function unfold(open: boolean): void {
  more.setAttribute("aria-expanded", String(open));
  extras.hidden = !open;
}

/** Shown on the folded line, so the lifetime and the files are never out of sight. */
function showSummary(): void {
  const count = files.length;
  const what = count === 0 ? "Files" : count === 1 ? "1 file" : `${count} files`;
  const name = unit.selectedOptions[0]?.text ?? "";
  const value = lifetime.value.trim();
  summary.textContent = `${what} · ${value} ${value === "1" ? name.replace(/s$/, "") : name}`;
}

function showForm(error: string): void {
  showView("view-form");
  setText(formError, error);
  if (error) {
    formError.focus();
  }
}

function showTextSize(): void {
  const size = new TextEncoder().encode(text.value).length;
  textSize.textContent = `${size} / ${MAX_TEXT_SIZE} bytes`;
  textSize.classList.toggle("over", size > MAX_TEXT_SIZE);
}

function showFiles(): void {
  fileList.replaceChildren(...files.map((file) => {
    const name = document.createElement("bdi");
    name.textContent = cleanFileName(file.name);
    const size = document.createElement("span");
    size.className = "muted";
    size.textContent = formatBytes(file.size);
    const remove = document.createElement("button");
    remove.type = "button";
    remove.className = "remove";
    remove.textContent = "×";
    remove.setAttribute("aria-label", `Remove ${name.textContent}`);
    remove.onclick = () => {
      files = files.filter((other) => other !== file);
      showFiles();
      addFiles.focus();
    };
    const item = document.createElement("li");
    item.append(name, size, remove);
    return item;
  }));
  const total = files.reduce((sum, file) => sum + file.size, 0);
  fileTotal.textContent = files.length === 0
    ? `Up to ${MAX_FILES} files, ${formatBytes(MAX_FILES_SIZE)} in total.`
    : `${files.length} / ${MAX_FILES} files, ${formatBytes(total)} / ${formatBytes(MAX_FILES_SIZE)}`;
  fileTotal.classList.toggle("over", files.length > MAX_FILES || total > MAX_FILES_SIZE);
  showSummary();
}

function add(chosen: FileList | null | undefined): void {
  files.push(...(chosen ?? []));
  unfold(true);
  showFiles();
}

function describeLimit(error: ProtocolError): string {
  switch (error.code) {
    case "empty":
      return "Enter a text or add a file.";
    case "invalid_text":
      return "The text contains broken characters. Remove them and try again.";
    case "text_too_large": {
      const size = encodeUtf8(text.value)?.length ?? 0;
      return `The text is too long by ${formatBytes(size - MAX_TEXT_SIZE)}. Letters may take several bytes. Attach a long text as a file.`;
    }
    case "too_many_files":
      return `A note can have up to ${MAX_FILES} files.`;
    case "files_too_large": {
      const total = files.reduce((sum, file) => sum + file.size, 0);
      return `The files exceed ${formatBytes(MAX_FILES_SIZE)} by ${formatBytes(total - MAX_FILES_SIZE)}.`;
    }
    case "invalid_name": {
      const bad = files.find((file) => {
        const size = encodeUtf8(file.name)?.length ?? 0;
        return size < 1 || size > MAX_NAME_SIZE;
      });
      return `The name of the file “${cleanFileName(bad?.name ?? "")}” is too long or has broken characters. Rename it.`;
    }
    default:
      return "The note cannot be encrypted.";
  }
}

async function submit(): Promise<void> {
  const ttl = parseLifetime(lifetime.value, Number(unit.value), Date.now() / 1000);
  if (typeof ttl === "string") {
    unfold(true);
    showForm(ttl);
    lifetime.focus();
    return;
  }
  let note: SealedNote;
  try {
    checkLimits(text.value, files);
    guardPage(true);
    showProgress("Encrypting the note…", "");
    const contents: { name: string; data: Bytes }[] = [];
    for (const file of files) {
      contents.push({ name: file.name, data: await readFile(file) });
    }
    note = await sealNote({ text: text.value, files: contents });
  } catch (error) {
    guardPage(false);
    const aboutText = error instanceof ProtocolError && ["empty", "invalid_text", "text_too_large"].includes(error.code);
    if (!aboutText) {
      unfold(true); // the problem is in the files
    }
    showForm(error instanceof ProtocolError ? describeLimit(error)
      : error instanceof FileError ? error.message
      : "The note could not be encrypted. The files may be too large for this device.");
    return;
  }
  await upload(note, ttl);
}

class FileError extends Error {}

async function readFile(file: File): Promise<Bytes> {
  let data: Bytes;
  try {
    data = new Uint8Array(await file.arrayBuffer());
  } catch {
    throw new FileError(`The file “${cleanFileName(file.name)}” cannot be read. Remove it and add it again.`);
  }
  if (data.length !== file.size) {
    throw new FileError(`The file “${cleanFileName(file.name)}” has changed. Remove it and add it again.`);
  }
  return data;
}

/** A repeat sends the same note, so a lost answer does not create a second one. */
async function upload(note: SealedNote, ttl: number): Promise<void> {
  guardPage(true);
  showProgress("Sending the encrypted note…", "Keep this page open.");
  let status: Status;
  try {
    status = await createNote(note, ttl, setProgress);
  } catch (error) {
    if (error instanceof ApiError && error.code === "invalid_ttl") {
      guardPage(false);
      unfold(true);
      showForm("The server does not accept this lifetime. Choose a shorter one.");
      return;
    }
    const repeat = error instanceof ApiError && error.code === "conflict" ? submit : () => upload(note, ttl);
    byId("failed-text", HTMLElement).textContent = describeCreateFailure(error);
    byId("failed-retry", HTMLButtonElement).onclick = () => void repeat();
    byId("failed-edit", HTMLButtonElement).onclick = () => {
      guardPage(false);
      showForm("");
    };
    showView("view-failed");
    return;
  }
  if (status.state !== "available") {
    // An earlier attempt created it, but its answer was lost.
    guardPage(false);
    showForm("The note was sent, but expired before its links could be shown. Create it again.");
    return;
  }
  showLinks(note, status);
}

function describeCreateFailure(error: unknown): string {
  const code = error instanceof ApiError ? error.code : "unexpected";
  switch (code) {
    case "forbidden":
      return "Notes can be created only from the internal network or VPN.";
    case "storage_full":
      return "The server has no space for new notes. Try again later.";
    case "timeout":
      return "The connection is too slow: the note was not sent in time.";
    case "conflict":
      return "The server already has another note with the same identifier. Try again.";
    case "invalid_request":
    case "length_required":
    case "too_large":
    case "unsupported_media_type":
      return "The server refused the note. Reload the page; if this happens again, tell the administrator.";
    default:
      return describeFailure(error instanceof ApiError ? error : new ApiError("unexpected"));
  }
}

function showLinks(note: SealedNote, status: Status): void {
  text.value = "";
  files = [];
  showFiles();
  readLink.value = buildLink(config.publicBaseURL, note.readLink);
  manageLink.value = buildLink(config.publicBaseURL, note.manageLink);
  openManage.href = manageLink.value;
  const at = formatTime(status.expiresAt);
  countdown.start(status, (remaining) => {
    expiry.textContent = `Expires in ${formatDuration(remaining)}, on ${at}.`;
  }, () => {
    expiry.textContent = `Expired on ${at}.`;
  });
  showView("view-links");
}

form.addEventListener("submit", (event) => {
  event.preventDefault();
  void submit();
});
text.addEventListener("input", showTextSize);
picker.addEventListener("change", () => {
  add(picker.files);
  picker.value = ""; // the same file may be added again after it was removed
});
addFiles.addEventListener("click", () => picker.click());
more.addEventListener("click", () => unfold(more.getAttribute("aria-expanded") !== "true"));
lifetime.addEventListener("input", showSummary);
unit.addEventListener("change", showSummary);
// Files dropped anywhere on the form are attached.
form.addEventListener("dragover", (event) => {
  if (event.dataTransfer?.types.includes("Files")) {
    event.preventDefault();
    event.dataTransfer.dropEffect = "copy";
  }
});
form.addEventListener("drop", (event) => {
  if (event.dataTransfer?.types.includes("Files")) {
    event.preventDefault();
    add(event.dataTransfer.files);
  }
});
byId("read-copy", HTMLButtonElement).addEventListener("click", (event) => {
  void copy(event.currentTarget as HTMLButtonElement, readLink.value, readLink).then(() => {
    guardPage(false);
  });
});
byId("manage-copy", HTMLButtonElement).addEventListener("click", (event) => {
  void copy(event.currentTarget as HTMLButtonElement, manageLink.value, manageLink);
});
byId("links-new", HTMLButtonElement).addEventListener("click", newNote);
// The form has no address of its own: it is reached through this button only.
byId("landing-create", HTMLButtonElement).addEventListener("click", newNote);

void start();
