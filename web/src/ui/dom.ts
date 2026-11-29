export function byId<T extends HTMLElement>(id: string, type: new () => T): T {
  const element = document.getElementById(id);
  if (!(element instanceof type)) {
    throw new Error(`element ${id} is missing`);
  }
  return element;
}

/** Shows one view and hides the others. The heading takes the focus, so screen readers notice. */
export function showView(id: string): void {
  for (const view of document.querySelectorAll<HTMLElement>("[data-view]")) {
    view.hidden = view.id !== id;
  }
  document.querySelector<HTMLElement>(`#${id} h2`)?.focus();
}

/** An empty text hides the element. */
export function setText(element: HTMLElement, text: string): void {
  element.textContent = text;
  element.hidden = text === "";
}

export function showMessage(title: string, text: string, action?: { label: string; run: () => void }): void {
  byId("message-title", HTMLElement).textContent = title;
  setText(byId("message-text", HTMLElement), text);
  const button = byId("message-action", HTMLButtonElement);
  button.textContent = action?.label ?? "";
  button.hidden = !action;
  button.onclick = action?.run ?? null;
  showView("view-message");
}

/** An unknown total or zero shows an activity without an end. */
export function showProgress(title: string, text: string): void {
  byId("progress-title", HTMLElement).textContent = title;
  setText(byId("progress-text", HTMLElement), text);
  setProgress(0, null);
  showView("view-progress");
}

export function setProgress(done: number, total: number | null): void {
  const bar = byId("progress-bar", HTMLProgressElement);
  if (total) {
    bar.max = total;
    bar.value = Math.min(done, total);
  } else {
    bar.removeAttribute("value");
  }
}

let guarded = false;
addEventListener("beforeunload", (event) => {
  if (guarded) {
    event.preventDefault();
  }
});

/** Makes the browser ask before it leaves a page whose state cannot be restored. */
export function guardPage(on: boolean): void {
  guarded = on;
}

/** Copies the text and tells about it in the button. */
export async function copy(button: HTMLButtonElement, text: string, fallback: HTMLElement): Promise<void> {
  const label = (button.dataset["label"] ??= button.textContent);
  let result = "Copied";
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    // Not allowed: select it, so that the user can copy it by hand.
    if (fallback instanceof HTMLInputElement) {
      fallback.focus();
      fallback.select();
    } else {
      getSelection()?.selectAllChildren(fallback);
    }
    result = "Press Ctrl+C or ⌘C";
  }
  button.textContent = result;
  setTimeout(() => {
    button.textContent = label;
  }, 2500);
}
