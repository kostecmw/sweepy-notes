import { type Bytes, decodeBase64url, encodeBase64url } from "./bytes.ts";
import { ProtocolError } from "./errors.ts";

export const ID_SIZE = 16;
export const SECRET_SIZE = 32;

export type LinkKind = "read" | "manage";

export interface Link {
  kind: LinkKind;
  id: Bytes;
  /** S or M, depending on the kind */
  secret: Bytes;
}

/** origin is PUBLIC_BASE_URL, without a trailing slash. */
export function buildLink(origin: string, link: Link): string {
  const page = link.kind === "read" ? "n" : "m";
  return `${origin}/${page}/${encodeBase64url(link.id)}#v1.${encodeBase64url(link.secret)}`;
}

/** Takes pathname and hash of a location. Nothing may be requested before it succeeds. */
export function parseLink(location: { pathname: string; hash: string }): Link {
  const path = /^\/([nm])\/([^/]*)$/.exec(location.pathname);
  const id = path && decodeBase64url(path[2] ?? "", ID_SIZE);
  if (!path || !id) {
    throw new ProtocolError("invalid_link");
  }
  const fragment = /^#v([1-9][0-9]*)\.(.*)$/s.exec(location.hash);
  if (!fragment) {
    throw new ProtocolError("invalid_link");
  }
  if (fragment[1] !== "1") {
    throw new ProtocolError("unsupported_version");
  }
  const secret = decodeBase64url(fragment[2] ?? "", SECRET_SIZE);
  if (!secret) {
    throw new ProtocolError("invalid_link");
  }
  return { kind: path[1] === "n" ? "read" : "manage", id, secret };
}
