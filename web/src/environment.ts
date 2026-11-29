import { openNote, sealNote } from "./protocol/note.ts";

/** The browser features the client cannot work without. */
export interface Environment {
  isSecureContext: boolean;
  crypto?: { subtle?: unknown };
}

const UNSUPPORTED = "This browser does not support the required encryption.";

/** Returns a message for the user, or null when the browser is suitable. */
export function environmentProblem(env: Environment): string | null {
  if (!env.isSecureContext) {
    return "This page must be opened over HTTPS.";
  }
  if (!env.crypto?.subtle) {
    return UNSUPPORTED;
  }
  return null;
}

/**
 * Seals and opens a note, because a browser may have Web Crypto without the algorithms in use.
 * A reader must not learn that after the only delivery.
 */
export async function encryptionProblem(): Promise<string | null> {
  try {
    const note = await sealNote({ text: "x", files: [] });
    return (await openNote(note.readLink, note.container)).text === "x" ? null : UNSUPPORTED;
  } catch {
    return UNSUPPORTED;
  }
}
