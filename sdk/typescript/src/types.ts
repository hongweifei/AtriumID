/** Status of a global platform identity in the directory. */
export type IdentityStatus = "active" | "suspended" | "merged";

/** Status transitions accepted by the platform status endpoint. */
export type MutableIdentityStatus = "active" | "suspended";

/** A person-level identity that can be linked to accounts in several tenants. */
export interface PlatformIdentity {
  id: string;
  primary_email: string;
  display_name: string;
  status: IdentityStatus;
  created_at: string;
  updated_at: string;
  merged_into: string | null;
}

/** A tenant-scoped account linked to a platform identity. */
export interface IdentityMembership {
  tenant_id: string;
  tenant_slug: string;
  tenant_name: string;
  user_id: string;
  username: string;
  email: string;
  user_status: string;
  link_source: string | null;
  linked_at: string;
}

/** One page of the platform identity directory. */
export interface IdentityPage {
  identities: PlatformIdentity[];
  next_cursor: string | null;
}

/** Memberships of one platform identity. */
export interface MembershipList {
  memberships: IdentityMembership[];
}

export interface ListIdentitiesParams {
  /** Free-text directory search (email and display name). */
  query?: string;
  status?: IdentityStatus;
  /** Page size, 1..100. The server default is 50. */
  limit?: number;
  /** Opaque cursor returned by a previous page. */
  cursor?: string;
}

export interface AddMembershipInput {
  tenant_id: string;
  user_id: string;
  link_source?: string;
}

export interface MergeIdentitiesInput {
  source_id: string;
  target_id: string;
}

/** RFC 7807 problem document returned as application/problem+json. */
export interface ProblemDetails {
  type: string;
  title: string;
  status: number;
  detail?: string;
  code?: string;
  instance?: string;
}
