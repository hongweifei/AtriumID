import {
  AtriumProblemError,
  AtriumProtocolError,
  AtriumTransportError,
} from "./errors.js";
import type {
  AddMembershipInput,
  IdentityMembership,
  IdentityPage,
  ListIdentitiesParams,
  MembershipList,
  MergeIdentitiesInput,
  MutableIdentityStatus,
  PlatformIdentity,
  ProblemDetails,
} from "./types.js";

/** Minimal fetch contract; the global fetch, undici, or a test double all fit. */
export type FetchLike = (
  input: string | URL,
  init?: RequestInit,
) => Promise<Response>;

export interface AtriumPlatformClientOptions {
  /** Identity service root, for example `https://identity.example.com`. */
  baseUrl: string;
  /**
   * Platform admin or service token. Only send this from a trusted server
   * process; it must never be embedded in a browser application.
   */
  adminToken: string;
  fetch?: FetchLike;
}

const API_PREFIX = "/platform/v1";
const DEFAULT_PAGE_SIZE = 50;
const MAX_PAGE_SIZE = 100;

function encodeSegment(value: string): string {
  return encodeURIComponent(value);
}

function buildListQuery(params: ListIdentitiesParams): string {
  const search = new URLSearchParams();
  if (params.query !== undefined && params.query !== "") {
    search.set("query", params.query);
  }
  if (params.status !== undefined) {
    search.set("status", params.status);
  }
  if (params.limit !== undefined) {
    if (
      !Number.isInteger(params.limit) ||
      params.limit < 1 ||
      params.limit > MAX_PAGE_SIZE
    ) {
      throw new RangeError(
        `limit must be an integer between 1 and ${MAX_PAGE_SIZE}`,
      );
    }
    search.set("limit", String(params.limit));
  }
  if (params.cursor !== undefined && params.cursor !== "") {
    search.set("cursor", params.cursor);
  }
  const encoded = search.toString();
  return encoded === "" ? "" : `?${encoded}`;
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, unknown>;
}

function readString(
  record: Record<string, unknown>,
  key: string,
): string | undefined {
  const value = record[key];
  return typeof value === "string" ? value : undefined;
}

async function readProblem(response: Response): Promise<ProblemDetails> {
  const fallback: ProblemDetails = {
    type: "about:blank",
    title: response.statusText === "" ? `HTTP ${response.status}` : response.statusText,
    status: response.status,
  };
  let raw: unknown;
  try {
    raw = await response.json();
  } catch {
    return fallback;
  }
  const record = asRecord(raw);
  if (record === undefined) {
    return fallback;
  }
  const type = readString(record, "type") ?? fallback.type;
  const title = readString(record, "title") ?? fallback.title;
  const detail = readString(record, "detail");
  const code = readString(record, "code");
  const instance = readString(record, "instance");
  const rawStatus = record["status"];
  const status =
    typeof rawStatus === "number" && Number.isFinite(rawStatus)
      ? rawStatus
      : response.status;
  return {
    type,
    title,
    status,
    ...(detail === undefined ? {} : { detail }),
    ...(code === undefined ? {} : { code }),
    ...(instance === undefined ? {} : { instance }),
  };
}

/**
 * Server-side client for the Atrium platform identity API.
 *
 * The token is attached only as an `Authorization: Bearer` header. It is never
 * placed in a query string, path, log line, or error message.
 */
export class AtriumPlatformClient {
  readonly #baseUrl: string;
  readonly #adminToken: string;
  readonly #fetch: FetchLike;

  constructor(options: AtriumPlatformClientOptions) {
    if (options.baseUrl.trim() === "") {
      throw new TypeError("baseUrl is required");
    }
    if (options.adminToken.trim() === "") {
      throw new TypeError("adminToken is required");
    }
    this.#baseUrl = options.baseUrl.replace(/\/+$/, "");
    this.#adminToken = options.adminToken;
    if (options.fetch !== undefined) {
      this.#fetch = options.fetch;
      return;
    }
    const globalFetch = globalThis.fetch;
    if (typeof globalFetch !== "function") {
      throw new TypeError(
        "fetch is not available; pass a fetch implementation explicitly",
      );
    }
    this.#fetch = globalFetch.bind(globalThis);
  }

  /** Returns one page of identities. The cursor is opaque; never parse it. */
  async listIdentities(
    params: ListIdentitiesParams = {},
  ): Promise<IdentityPage> {
    const query = buildListQuery(params);
    return this.#request<IdentityPage>(
      "GET",
      `${API_PREFIX}/identities${query}`,
    );
  }

  /** Returns a single identity, including merged tombstones. */
  async getIdentity(identityId: string): Promise<PlatformIdentity> {
    return this.#request<PlatformIdentity>(
      "GET",
      `${API_PREFIX}/identities/${encodeSegment(identityId)}`,
    );
  }

  /** Returns every tenant membership linked to the identity. */
  async listMemberships(identityId: string): Promise<MembershipList> {
    return this.#request<MembershipList>(
      "GET",
      `${API_PREFIX}/identities/${encodeSegment(identityId)}/memberships`,
    );
  }

  /** Links an existing tenant account to the identity. */
  async addMembership(
    identityId: string,
    input: AddMembershipInput,
  ): Promise<IdentityMembership> {
    return this.#request<IdentityMembership>(
      "POST",
      `${API_PREFIX}/identities/${encodeSegment(identityId)}/memberships`,
      { body: input },
    );
  }

  /** Removes one tenant account link. A 204 response resolves to `void`. */
  async removeMembership(
    identityId: string,
    tenantId: string,
    userId: string,
  ): Promise<void> {
    await this.#request<unknown>(
      "DELETE",
      `${API_PREFIX}/identities/${encodeSegment(identityId)}/memberships/` +
        `${encodeSegment(tenantId)}/${encodeSegment(userId)}`,
    );
  }

  /** Sets the directory status. Tenant credentials and sessions are untouched. */
  async setIdentityStatus(
    identityId: string,
    status: MutableIdentityStatus,
  ): Promise<PlatformIdentity> {
    return this.#request<PlatformIdentity>(
      "POST",
      `${API_PREFIX}/identities/${encodeSegment(identityId)}/status`,
      { body: { status } },
    );
  }

  /** Merges the source identity into the target and returns the target. */
  async mergeIdentities(
    input: MergeIdentitiesInput,
  ): Promise<PlatformIdentity> {
    return this.#request<PlatformIdentity>(
      "POST",
      `${API_PREFIX}/identities/merge`,
      { body: input },
    );
  }

  /**
   * Walks all pages of the identity directory. Stops on `next_cursor === null`.
   * A cursor that does not advance is treated as a protocol error.
   */
  async *iterateIdentities(
    params: ListIdentitiesParams = {},
  ): AsyncGenerator<PlatformIdentity, void, void> {
    let cursor = params.cursor;
    for (;;) {
      const page = await this.listIdentities(
        cursor === undefined ? params : { ...params, cursor },
      );
      for (const identity of page.identities) {
        yield identity;
      }
      const next = page.next_cursor;
      if (next === null || next === "") {
        return;
      }
      if (next === cursor) {
        throw new AtriumProtocolError(
          "Identity pagination cursor did not advance",
        );
      }
      cursor = next;
    }
  }

  async #request<T>(
    method: string,
    path: string,
    options: { body?: unknown } = {},
  ): Promise<T> {
    const headers: Record<string, string> = {
      Accept: "application/json",
      Authorization: `Bearer ${this.#adminToken}`,
    };
    const init: RequestInit = { method, headers };
    if (options.body !== undefined) {
      headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(options.body);
    }

    let response: Response;
    try {
      response = await this.#fetch(`${this.#baseUrl}${path}`, init);
    } catch (cause) {
      throw new AtriumTransportError(
        `Atrium request failed before receiving a response: ${method} ${path}`,
        cause,
      );
    }

    if (!response.ok) {
      throw new AtriumProblemError(await readProblem(response));
    }
    if (response.status === 204) {
      return undefined as T;
    }

    let text: string;
    try {
      text = await response.text();
    } catch (cause) {
      throw new AtriumProtocolError(
        `Could not read the Atrium response body: ${method} ${path}`,
        cause,
      );
    }
    if (text.trim() === "") {
      throw new AtriumProtocolError(
        `Atrium returned an empty body where JSON was required: ${method} ${path}`,
      );
    }
    try {
      return JSON.parse(text) as T;
    } catch (cause) {
      throw new AtriumProtocolError(
        `Atrium returned invalid JSON: ${method} ${path}`,
        cause,
      );
    }
  }
}

export const platformClientDefaults = {
  pageSize: DEFAULT_PAGE_SIZE,
  maxPageSize: MAX_PAGE_SIZE,
} as const;
