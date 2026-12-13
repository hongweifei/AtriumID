import type { FetchLike } from "../src/client.ts";

export interface RecordedRequest {
  url: string;
  init: RequestInit;
}

export interface RecordingFetch {
  requests: RecordedRequest[];
  fetch: FetchLike;
}

export function recordingFetch(
  handler: (url: string, init: RequestInit) => Response | Promise<Response>,
): RecordingFetch {
  const requests: RecordedRequest[] = [];
  const fetchImpl: FetchLike = async (input, init) => {
    const url = typeof input === "string" ? input : input.toString();
    const request = init ?? {};
    requests.push({ url, init: request });
    return handler(url, request);
  };
  return { requests, fetch: fetchImpl };
}

export function jsonResponse(
  body: unknown,
  status = 200,
  headers: Record<string, string> = {},
): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  });
}

export function requestHeader(
  init: RequestInit,
  name: string,
): string | undefined {
  const headers = init.headers;
  if (headers === undefined) {
    return undefined;
  }
  if (headers instanceof Headers) {
    return headers.get(name) ?? undefined;
  }
  if (Array.isArray(headers)) {
    const lower = name.toLowerCase();
    for (const [key, value] of headers) {
      if (key.toLowerCase() === lower) {
        return value;
      }
    }
    return undefined;
  }
  const record = headers as Record<string, string>;
  return record[name] ?? record[name.toLowerCase()];
}

export function responseBody(init: RequestInit): string {
  return typeof init.body === "string" ? init.body : "";
}
