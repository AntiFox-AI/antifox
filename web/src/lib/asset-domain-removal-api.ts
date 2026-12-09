import { getSpaceId } from "@/hooks/use-space";
import { apiHttp } from "@/lib/api";

export type DomainRemovalMode = "remove" | "keep" | "filtered";
export type DomainRemovalSource = "selected" | "paste" | "filtered" | "keep";
export type DomainRemovalIPPolicy = "remove" | "keep" | "exclude";
export type AssetExclusionKind = "domain" | "ip";

export interface DomainRemovalRequest {
  domains: string[];
  mode: DomainRemovalMode;
  dsl?: string;
  ip_policy: DomainRemovalIPPolicy;
  exclude_future: boolean;
  reason?: string;
  preview_token?: string;
}

export interface DomainRemovalPreview {
  domains: string[];
  mode: DomainRemovalMode;
  ip_policy: DomainRemovalIPPolicy;
  exclude_future: boolean;
  counts: { root_domain: number; subdomain: number; service: number; endpoint: number; ip: number };
  total: number;
  shared_ip_count: number;
  related_ip_count: number;
  ip_updated_count: number;
  exclusions_added: number;
  ip_exclusions_added: number;
  preview_token: string;
  root_count: number;
}

export interface AssetExclusion {
  kind: AssetExclusionKind;
  value: string;
  reason: string;
  created_at: string;
  created_by: string;
}

export function splitDomainList(value: string): string[] {
  return [
    ...new Set(
      value
        .split(/[\s,;，；、]+/u)
        .map((domain) => domain.trim().toLowerCase().replace(/\.$/u, ""))
        .filter(Boolean),
    ),
  ];
}

export function isExpiredDomainRemovalPreview(error: unknown): boolean {
  return typeof error === "object" && error !== null && "status" in error && error.status === 409;
}

// Bind every request to the space in which the dialog was opened. apiHttp's
// default follows the active tab; overriding the header avoids a space switch
// accidentally applying an already previewed action to another space.
function request<T>(spaceId: string, path: string, init?: RequestInit): Promise<T> {
  if (!spaceId || getSpaceId() !== spaceId) {
    return Promise.reject(new Error("Research space changed"));
  }
  return apiHttp<T>(path, {
    ...init,
    headers: { ...init?.headers, "X-Space-ID": spaceId },
  });
}

export const assetDomainRemovalApi = {
  preview(spaceId: string, body: DomainRemovalRequest, signal?: AbortSignal) {
    return request<DomainRemovalPreview>(spaceId, "/assets/root-domains/preview", {
      method: "POST",
      body: JSON.stringify(body),
      signal,
    });
  },
  remove(spaceId: string, body: DomainRemovalRequest, signal?: AbortSignal) {
    return request<DomainRemovalPreview>(spaceId, "/assets/root-domains/remove", {
      method: "POST",
      body: JSON.stringify(body),
      signal,
    });
  },
  exclusions(spaceId: string, signal?: AbortSignal) {
    return request<{ items: AssetExclusion[] }>(spaceId, "/assets/root-domain-exclusions", { signal });
  },
  release(spaceId: string, kind: AssetExclusionKind, values: string[], signal?: AbortSignal) {
    return request<{ deleted: number }>(spaceId, "/assets/root-domain-exclusions", {
      method: "DELETE",
      body: JSON.stringify({ kind, values }),
      signal,
    });
  },
};
