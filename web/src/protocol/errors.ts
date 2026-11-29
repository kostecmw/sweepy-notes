export type ProtocolErrorCode =
  // Links
  | "invalid_link"
  // A link or container of a newer version
  | "unsupported_version"
  // Contents the author must change
  | "empty"
  | "invalid_text"
  | "text_too_large"
  | "too_many_files"
  | "invalid_name"
  | "files_too_large"
  // The container is damaged or belongs to another note or key
  | "corrupt";

/** The message is the code only: it never holds secrets or contents. */
export class ProtocolError extends Error {
  readonly code: ProtocolErrorCode;

  constructor(code: ProtocolErrorCode) {
    super(code);
    this.name = "ProtocolError";
    this.code = code;
  }
}
