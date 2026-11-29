import { type Bytes, encodeBase64url } from "./bytes.ts";
import { type NoteContent, openContainer, sealContainer } from "./container.ts";
import { accessHash, deriveEncryptionKey } from "./keys.ts";
import { ID_SIZE, type Link, SECRET_SIZE } from "./links.ts";
import { ProtocolError } from "./errors.ts";

/** Everything needed to create a note. A repeated request must send the same values. */
export interface SealedNote {
  /** For the path of the request */
  id: string;
  readHash: string;
  manageHash: string;
  container: Bytes;
  /** Secret: for the author only */
  readLink: Link;
  manageLink: Link;
}

export async function sealNote(content: NoteContent): Promise<SealedNote> {
  const id = random(ID_SIZE);
  const readSecret = random(SECRET_SIZE);
  const manageSecret = random(SECRET_SIZE);
  const key = await deriveEncryptionKey(id, readSecret, "encrypt");
  return {
    id: encodeBase64url(id),
    readHash: await accessHash("read", id, readSecret),
    manageHash: await accessHash("manage", id, manageSecret),
    container: await sealContainer(key, id, content),
    readLink: { kind: "read", id, secret: readSecret },
    manageLink: { kind: "manage", id, secret: manageSecret },
  };
}

export async function openNote(link: Link, container: Bytes): Promise<NoteContent> {
  if (link.kind !== "read") {
    throw new ProtocolError("invalid_link"); // the manage link has no key
  }
  return openContainer(await deriveEncryptionKey(link.id, link.secret, "decrypt"), link.id, container);
}

function random(size: number): Bytes {
  return crypto.getRandomValues(new Uint8Array(size));
}
