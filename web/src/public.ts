import { encryptionProblem, environmentProblem } from "./environment.ts";
import { managePage } from "./manage.ts";
import { type Link, parseLink } from "./protocol/links.ts";
import { readPage } from "./read.ts";
import { showMessage } from "./ui/dom.ts";
import { UNAVAILABLE } from "./ui/status.ts";

/** Nothing is requested until the link and the browser are known to be good. */
async function start(): Promise<void> {
  if (location.pathname === "/") {
    showMessage("Open a link", "To read a note, open the link its author sent you. Notes are created on another page, from the internal network.");
    return;
  }
  let link: Link;
  try {
    link = parseLink(location);
  } catch {
    showMessage(UNAVAILABLE.title, UNAVAILABLE.text);
    return;
  }
  const problem = environmentProblem(window) ?? (await encryptionProblem());
  if (problem) {
    showMessage("This browser cannot open the note", `${problem} The note was not opened: you can use the link in another browser.`);
    return;
  }
  await (link.kind === "read" ? readPage(link) : managePage(link));
}

// A corrected link of the same note changes the fragment only, and the browser does not reload.
addEventListener("hashchange", () => {
  location.reload();
});

void start();
