// The HTTP API of docs/protocol.md, section 5. Nothing here is repeated automatically.
import { type Bytes, concat } from "./protocol/bytes.ts";
import { MAX_CONTAINER_SIZE } from "./protocol/container.ts";
import type { SealedNote } from "./protocol/note.ts";

const states = ["available", "issued", "revoked", "expired", "closed"] as const;
export type State = (typeof states)[number];

/** Times are in Unix seconds of the server. */
export interface Status {
  state: State;
  serverTime: number;
  expiresAt: number;
  endedAt: number | null;
}

export interface Config {
  publicBaseURL: string;
  defaultTTL: number;
}

const serverCodes = [
  "unavailable", "ended", "invalid_request", "invalid_ttl", "forbidden", "timeout", "conflict", "length_required", "too_large",
  "unsupported_media_type", "rate_limited", "internal", "temporarily_unavailable", "storage_full",
] as const;

export type ApiErrorCode =
  | (typeof serverCodes)[number]
  // No answer. The request may have been executed.
  | "network"
  // The answer is not of this API, for example of a proxy. The request may have been executed.
  | "unexpected"
  // The delivery has begun but did not finish: the note is lost.
  | "interrupted";

/** The message is the code only: it never holds secrets or contents. */
export class ApiError extends Error {
  readonly code: ApiErrorCode;
  /** With "ended" */
  readonly status: Status | null;
  /** Seconds, with "rate_limited" */
  readonly retryAfter: number | null;

  constructor(code: ApiErrorCode, status: Status | null = null, retryAfter: number | null = null) {
    super(code);
    this.name = "ApiError";
    this.code = code;
    this.status = status;
    this.retryAfter = retryAfter;
  }
}

/** For requests whose answer is short and which are safe to repeat. */
const TIMEOUT = 30_000;
/** The server stops an upload after 9 minutes. */
const UPLOAD_TIMEOUT = 600_000;

export async function getConfig(): Promise<Config> {
  const response = await send("/api/config", { signal: AbortSignal.timeout(TIMEOUT) });
  const body = await json(response);
  if (response.status !== 200) {
    throw failure(response.status, body, response.headers.get("Retry-After"));
  }
  const url = body?.["public_base_url"];
  const ttl = body?.["default_ttl"];
  if (typeof url !== "string" || !isOrigin(url) || !isTime(ttl) || ttl < 1) {
    throw new ApiError("unexpected");
  }
  return { publicBaseURL: url, defaultTTL: ttl };
}

export function getStatus(id: string, token: string): Promise<Status> {
  return statusRequest(id, "status", token);
}

export function revoke(id: string, token: string): Promise<Status> {
  return statusRequest(id, "revoke", token);
}

async function statusRequest(id: string, operation: "status" | "revoke", token: string): Promise<Status> {
  const response = await post(id, operation, token, AbortSignal.timeout(TIMEOUT));
  const body = await json(response);
  const status = parseStatus(body);
  if (response.status === 200 && status) {
    return status;
  }
  throw failure(response.status, body, response.headers.get("Retry-After"));
}

/**
 * Consumes the note. There is no timeout, because giving up would lose the content.
 * total is null when the size is unknown.
 */
export async function readNote(id: string, token: string, onProgress: (received: number, total: number | null) => void): Promise<Bytes> {
  const response = await post(id, "read", token, null);
  if (response.status !== 200) {
    throw failure(response.status, await json(response), response.headers.get("Retry-After"));
  }
  if (response.headers.get("Content-Type") !== "application/octet-stream") {
    throw new ApiError("unexpected");
  }
  const length = response.headers.get("Content-Length") ?? "";
  const total = /^[1-9][0-9]{0,8}$/.test(length) ? Number(length) : null;
  const chunks: Uint8Array[] = [];
  let received = 0;
  try {
    const reader = response.body?.getReader();
    for (;;) {
      const chunk = await reader?.read();
      if (!chunk || chunk.done) {
        break;
      }
      received += chunk.value.length;
      if (received > MAX_CONTAINER_SIZE) {
        void reader?.cancel().catch(() => undefined);
        break; // opening it will be refused
      }
      chunks.push(chunk.value);
      onProgress(received, total);
    }
  } catch {
    throw new ApiError("interrupted");
  }
  return concat(...chunks);
}

/** A repeated call with the same note is safe. fetch does not report the progress of an upload. */
export function createNote(note: SealedNote, ttl: number, onProgress: (sent: number, total: number) => void): Promise<Status> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open("PUT", `/api/notes/${note.id}`);
    xhr.timeout = UPLOAD_TIMEOUT;
    xhr.setRequestHeader("Content-Type", "application/octet-stream");
    xhr.setRequestHeader("Sweepy-Read-Hash", note.readHash);
    xhr.setRequestHeader("Sweepy-Manage-Hash", note.manageHash);
    xhr.setRequestHeader("Sweepy-TTL", String(ttl));
    xhr.upload.onprogress = (event) => {
      onProgress(event.loaded, event.total);
    };
    xhr.onload = () => {
      if (xhr.status === 0) {
        // Firefox reports a closed connection so, without an error event.
        reject(new ApiError("network"));
        return;
      }
      const body = parseJSON(xhr.responseText);
      const status = parseStatus(body);
      if ((xhr.status === 201 || xhr.status === 200) && status) {
        resolve(status);
      } else {
        reject(failure(xhr.status, body, xhr.getResponseHeader("Retry-After")));
      }
    };
    xhr.onerror = xhr.ontimeout = xhr.onabort = () => {
      reject(new ApiError("network"));
    };
    xhr.send(note.container);
  });
}

function post(id: string, operation: "status" | "read" | "revoke", token: string, signal: AbortSignal | null): Promise<Response> {
  return send(`/api/notes/${id}/${operation}`, { method: "POST", headers: { Authorization: `Bearer ${token}` }, signal });
}

async function send(path: string, init: RequestInit): Promise<Response> {
  try {
    return await fetch(path, { ...init, cache: "no-store", redirect: "error" });
  } catch {
    throw new ApiError("network");
  }
}

type JSONObject = Record<string, unknown>;

async function json(response: Response): Promise<JSONObject | null> {
  let text: string;
  try {
    text = await response.text();
  } catch {
    throw new ApiError("network");
  }
  return parseJSON(text);
}

function parseJSON(text: string): JSONObject | null {
  try {
    const value: unknown = JSON.parse(text);
    return typeof value === "object" && value !== null ? (value as JSONObject) : null;
  } catch {
    return null;
  }
}

/** The code must fit the error, so a page of a proxy is not taken for an answer of the server. */
function failure(httpStatus: number, body: JSONObject | null, retryAfter: string | null): ApiError {
  const code = httpStatus >= 400 ? serverCodes.find((known) => known === body?.["error"]) : undefined;
  switch (code) {
    case undefined:
      return new ApiError("unexpected");
    case "ended": {
      const status = parseStatus(body?.["status"]);
      return status && status.state !== "available" ? new ApiError(code, status) : new ApiError("unexpected");
    }
    case "rate_limited":
      return new ApiError(code, null, /^[0-9]{1,5}$/.test(retryAfter ?? "") ? Number(retryAfter) : null);
    default:
      return new ApiError(code);
  }
}

function parseStatus(value: unknown): Status | null {
  if (typeof value !== "object" || value === null) {
    return null;
  }
  const body = value as JSONObject;
  const state = states.find((known) => known === body["state"]);
  const serverTime = body["server_time"];
  const expiresAt = body["expires_at"];
  const endedAt = body["ended_at"];
  if (!state || !isTime(serverTime) || !isTime(expiresAt) || (endedAt !== null && !isTime(endedAt))) {
    return null;
  }
  return { state, serverTime, expiresAt, endedAt };
}

/** Seconds that fit the formats in use: up to the year 9999 or 12 digits */
function isTime(value: unknown): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 0 && value <= 999_999_999_999;
}

function isOrigin(text: string): boolean {
  try {
    const url = new URL(text);
    return (url.protocol === "https:" || url.protocol === "http:") && url.origin === text;
  } catch {
    return false;
  }
}
