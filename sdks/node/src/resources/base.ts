import type { ApiClient, HttpMethod, RequestOptions, WithResponse } from "../core.js";
import { paginate, type PagePromise } from "../pagination.js";

/**
 * Encode a path segment (IDs are opaque strings). "." and ".." are refused: fetch would resolve
 * them and send the request to another endpoint. encodeURIComponent escapes "/".
 */
export function seg(id: string): string {
  if (typeof id !== "string" || id === "") throw new TypeError("PayMesh: a non-empty id is required");
  if (id === "." || id === "..") throw new TypeError(`PayMesh: ${JSON.stringify(id)} is not a valid id`);
  return encodeURIComponent(id);
}

export abstract class APIResource {
  constructor(protected readonly client: ApiClient) {}

  protected _get<T>(path: string, query?: object, options?: RequestOptions): Promise<WithResponse<T>> {
    return this.client.request<T>({ method: "GET", path, query: query as Record<string, unknown> | undefined }, options);
  }

  protected _send<T>(method: HttpMethod, path: string, body?: unknown, options?: RequestOptions): Promise<WithResponse<T>> {
    return this.client.request<T>({ method, path, body }, options);
  }

  protected _post<T>(path: string, body?: unknown, options?: RequestOptions): Promise<WithResponse<T>> {
    return this._send<T>("POST", path, body, options);
  }

  protected _list<T>(path: string, params?: object, options?: RequestOptions): PagePromise<T> {
    return paginate<T>(this.client, path, params, options);
  }
}
