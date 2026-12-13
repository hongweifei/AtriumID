import type { ProblemDetails } from "./types.js";

/** An error response carrying an RFC 7807 problem document. */
export class AtriumProblemError extends Error {
  override readonly name = "AtriumProblemError";
  readonly problem: ProblemDetails;
  readonly status: number;
  readonly code: string | undefined;

  constructor(problem: ProblemDetails) {
    super(problem.detail ?? problem.title);
    this.problem = problem;
    this.status = problem.status;
    this.code = problem.code;
  }
}

/** The request never produced an HTTP response (DNS, TLS, offline, abort). */
export class AtriumTransportError extends Error {
  override readonly name = "AtriumTransportError";

  constructor(message: string, cause?: unknown) {
    super(message, cause === undefined ? undefined : { cause });
  }
}

/** A success response was not valid JSON where the contract requires JSON. */
export class AtriumProtocolError extends Error {
  override readonly name = "AtriumProtocolError";

  constructor(message: string, cause?: unknown) {
    super(message, cause === undefined ? undefined : { cause });
  }
}
