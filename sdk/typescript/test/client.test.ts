import { describe, expect, it } from "vitest";
import {
  AtriumPlatformClient,
  AtriumProblemError,
  AtriumProtocolError,
} from "../src/index.ts";
import {
  jsonResponse,
  recordingFetch,
  requestHeader,
  responseBody,
  type RecordedRequest,
} from "./helpers.ts";

const BASE_URL = "https://identity.example.com";
const TOKEN = "admin-token-value";

function createClient(
  handler: (url: string, init: RequestInit) => Response | Promise<Response>,
): { client: AtriumPlatformClient; requests: RecordedRequest[] } {
  const recording = recordingFetch(handler);
  const client = new AtriumPlatformClient({
    baseUrl: `${BASE_URL}/`,
    adminToken: TOKEN,
    fetch: recording.fetch,
  });
  return { client, requests: recording.requests };
}

const identity = {
  id: "11111111-1111-4111-8111-111111111111",
  primary_email: "alice@example.com",
  display_name: "Alice Chen",
  status: "active",
  created_at: "2026-01-05T09:30:00Z",
  updated_at: "2026-01-12T15:04:11Z",
  merged_into: null,
};

const membership = {
  tenant_id: "22222222-2222-4222-8222-222222222222",
  tenant_slug: "acme",
  tenant_name: "Acme",
  user_id: "33333333-3333-4333-8333-333333333333",
  username: "alice",
  email: "alice@acme.example",
  user_status: "active",
  link_source: "backfill",
  linked_at: "2026-01-06T10:00:00Z",
};

describe("AtriumPlatformClient", () => {
  it("lists identities with header auth, encoded query, and no token in the URL", async () => {
    const { client, requests } = createClient(() =>
      jsonResponse({ identities: [identity], next_cursor: "next-page" }),
    );

    const page = await client.listIdentities({
      query: "alice chen",
      status: "active",
      limit: 25,
      cursor: "opaque+/=",
    });

    expect(page.identities).toHaveLength(1);
    expect(page.next_cursor).toBe("next-page");
    expect(requests).toHaveLength(1);
    const request = requests[0]!;
    expect(request.url).toBe(
      `${BASE_URL}/platform/v1/identities?query=alice+chen&status=active&limit=25&cursor=opaque%2B%2F%3D`,
    );
    expect(request.init.method).toBe("GET");
    expect(requestHeader(request.init, "Authorization")).toBe(`Bearer ${TOKEN}`);
    expect(requestHeader(request.init, "Accept")).toBe("application/json");
    expect(request.url).not.toContain(TOKEN);
  });

  it("omits the query string when no list parameters are supplied", async () => {
    const { client, requests } = createClient(() =>
      jsonResponse({ identities: [], next_cursor: null }),
    );

    await client.listIdentities();

    expect(requests[0]!.url).toBe(`${BASE_URL}/platform/v1/identities`);
  });

  it("rejects out-of-range page sizes before sending a request", async () => {
    const { client, requests } = createClient(() =>
      jsonResponse({ identities: [], next_cursor: null }),
    );

    await expect(client.listIdentities({ limit: 0 })).rejects.toThrow(
      RangeError,
    );
    await expect(client.listIdentities({ limit: 101 })).rejects.toThrow(
      RangeError,
    );
    await expect(client.listIdentities({ limit: 1.5 })).rejects.toThrow(
      RangeError,
    );
    expect(requests).toHaveLength(0);
  });

  it("URL-encodes identity path segments", async () => {
    const { client, requests } = createClient(() => jsonResponse(identity));

    await client.getIdentity("a/b c");

    expect(requests[0]!.url).toBe(
      `${BASE_URL}/platform/v1/identities/a%2Fb%20c`,
    );
    expect(requests[0]!.init.method).toBe("GET");
  });

  it("posts a JSON membership body and parses the created membership", async () => {
    const { client, requests } = createClient(() =>
      jsonResponse(membership, 201),
    );

    const created = await client.addMembership(identity.id, {
      tenant_id: membership.tenant_id,
      user_id: membership.user_id,
      link_source: "manual",
    });

    expect(created).toEqual(membership);
    const request = requests[0]!;
    expect(request.init.method).toBe("POST");
    expect(requestHeader(request.init, "Content-Type")).toBe(
      "application/json",
    );
    expect(JSON.parse(responseBody(request.init))).toEqual({
      tenant_id: membership.tenant_id,
      user_id: membership.user_id,
      link_source: "manual",
    });
  });

  it("returns the existing membership on an idempotent 200 re-link", async () => {
    const { client, requests } = createClient(() =>
      jsonResponse(membership, 200),
    );

    const existing = await client.addMembership(identity.id, {
      tenant_id: membership.tenant_id,
      user_id: membership.user_id,
    });

    expect(existing).toEqual(membership);
    expect(requests[0]!.init.method).toBe("POST");
    expect(JSON.parse(responseBody(requests[0]!.init))).toEqual({
      tenant_id: membership.tenant_id,
      user_id: membership.user_id,
    });
  });

  it("omits an absent link_source from the serialized body", async () => {
    const { client, requests } = createClient(() =>
      jsonResponse(membership, 201),
    );

    await client.addMembership(identity.id, {
      tenant_id: membership.tenant_id,
      user_id: membership.user_id,
    });

    expect(JSON.parse(responseBody(requests[0]!.init))).toEqual({
      tenant_id: membership.tenant_id,
      user_id: membership.user_id,
    });
  });

  it("returns memberships from the nested endpoint", async () => {
    const { client, requests } = createClient(() =>
      jsonResponse({ memberships: [membership] }),
    );

    const result = await client.listMemberships(identity.id);

    expect(result.memberships).toEqual([membership]);
    expect(requests[0]!.url).toBe(
      `${BASE_URL}/platform/v1/identities/${identity.id}/memberships`,
    );
  });

  it("handles 204 responses for membership deletion", async () => {
    const { client, requests } = createClient(
      () => new Response(null, { status: 204 }),
    );

    await expect(
      client.removeMembership(
        identity.id,
        membership.tenant_id,
        membership.user_id,
      ),
    ).resolves.toBeUndefined();

    const request = requests[0]!;
    expect(request.init.method).toBe("DELETE");
    expect(request.url).toBe(
      `${BASE_URL}/platform/v1/identities/${identity.id}/memberships/${membership.tenant_id}/${membership.user_id}`,
    );
  });

  it("posts status changes and merges", async () => {
    const { client, requests } = createClient(() => jsonResponse(identity));

    await client.setIdentityStatus(identity.id, "suspended");
    expect(requests[0]!.init.method).toBe("POST");
    expect(requests[0]!.url).toBe(
      `${BASE_URL}/platform/v1/identities/${identity.id}/status`,
    );
    expect(JSON.parse(responseBody(requests[0]!.init))).toEqual({
      status: "suspended",
    });

    await client.mergeIdentities({
      source_id: "44444444-4444-4444-8444-444444444444",
      target_id: identity.id,
    });
    expect(requests[1]!.init.method).toBe("POST");
    expect(requests[1]!.url).toBe(
      `${BASE_URL}/platform/v1/identities/merge`,
    );
    expect(JSON.parse(responseBody(requests[1]!.init))).toEqual({
      source_id: "44444444-4444-4444-8444-444444444444",
      target_id: identity.id,
    });
  });

  it("maps RFC 7807 responses to AtriumProblemError", async () => {
    const { client } = createClient(() =>
      jsonResponse(
        {
          type: "https://identity.example.com/problems/membership-exists",
          title: "Conflict",
          status: 409,
          detail: "membership already exists",
          code: "membership_exists",
          instance: "/platform/v1/identities/x/memberships",
        },
        409,
        { "Content-Type": "application/problem+json" },
      ),
    );

    const error = await client
      .addMembership(identity.id, {
        tenant_id: membership.tenant_id,
        user_id: membership.user_id,
      })
      .catch((caught: unknown) => caught);

    expect(error).toBeInstanceOf(AtriumProblemError);
    const problemError = error as AtriumProblemError;
    expect(problemError.status).toBe(409);
    expect(problemError.code).toBe("membership_exists");
    expect(problemError.problem.type).toBe(
      "https://identity.example.com/problems/membership-exists",
    );
    expect(problemError.problem.detail).toBe("membership already exists");
  });

  it("falls back to the HTTP status for non-problem error bodies", async () => {
    const { client } = createClient(
      () => new Response("gateway down", { status: 503 }),
    );

    const error = await client.getIdentity(identity.id).catch(
      (caught: unknown) => caught,
    );

    expect(error).toBeInstanceOf(AtriumProblemError);
    const problemError = error as AtriumProblemError;
    expect(problemError.status).toBe(503);
    expect(problemError.problem.type).toBe("about:blank");
  });

  it("rejects an empty success body where JSON is required", async () => {
    const { client } = createClient(() => new Response(null, { status: 200 }));

    await expect(client.getIdentity(identity.id)).rejects.toBeInstanceOf(
      AtriumProtocolError,
    );
  });

  it("walks pages through next_cursor and stops at null", async () => {
    const secondIdentity = {
      ...identity,
      id: "55555555-5555-4555-8555-555555555555",
      primary_email: "bob@example.com",
    };
    const { client, requests } = createClient((url) => {
      if (url.includes("cursor=page-2")) {
        return jsonResponse({ identities: [secondIdentity], next_cursor: null });
      }
      return jsonResponse({ identities: [identity], next_cursor: "page-2" });
    });

    const seen: string[] = [];
    for await (const item of client.iterateIdentities({ limit: 1 })) {
      seen.push(item.id);
    }

    expect(seen).toEqual([identity.id, secondIdentity.id]);
    expect(requests).toHaveLength(2);
    expect(requests[1]!.url).toContain("cursor=page-2");
    expect(requests[1]!.url).toContain("limit=1");
  });

  it("fails fast when the pagination cursor does not advance", async () => {
    const { client } = createClient(() =>
      jsonResponse({ identities: [], next_cursor: "same" }),
    );

    const iterator = client.iterateIdentities({ cursor: "same" });
    await expect(iterator.next()).rejects.toBeInstanceOf(AtriumProtocolError);
  });

  it("requires a non-empty base URL and token", () => {
    expect(
      () =>
        new AtriumPlatformClient({
          baseUrl: " ",
          adminToken: TOKEN,
          fetch: recordingFetch(() => jsonResponse({})).fetch,
        }),
    ).toThrow(TypeError);
    expect(
      () =>
        new AtriumPlatformClient({
          baseUrl: BASE_URL,
          adminToken: " ",
          fetch: recordingFetch(() => jsonResponse({})).fetch,
        }),
    ).toThrow(TypeError);
  });
});
