import type { ApiClient, RequestOptions, ResponseMeta } from "./core.js";

/** Common list parameters (04 §4.1.4). */
export interface ListParams {
  /** 1–100, default 20. */
  limit?: number;
  /** Cursor: return items after this ID (use `next_cursor` of the previous page). */
  starting_after?: string;
}

interface ListEnvelope<T> {
  object: "list";
  data: T[];
  has_more: boolean;
  next_cursor: string | null;
  lastResponse?: ResponseMeta;
}

/** One page of a list endpoint. Iterating it with `for await` walks this and all following pages. */
export class Page<T> implements AsyncIterable<T> {
  readonly object = "list" as const;
  readonly data: T[];
  readonly has_more: boolean;
  readonly next_cursor: string | null;
  readonly lastResponse: ResponseMeta | undefined;

  constructor(
    envelope: ListEnvelope<T>,
    private readonly fetcher: (cursor: string) => Promise<Page<T>>,
  ) {
    this.data = Array.isArray(envelope.data) ? envelope.data : [];
    this.has_more = Boolean(envelope.has_more);
    this.next_cursor = envelope.next_cursor ?? null;
    this.lastResponse = envelope.lastResponse;
  }

  /** Cursor for the next page: `next_cursor`, falling back to the last item's `id`. */
  get nextPageCursor(): string | null {
    if (!this.has_more) return null;
    if (this.next_cursor) return this.next_cursor;
    const last = this.data[this.data.length - 1] as { id?: unknown } | undefined;
    return typeof last?.id === "string" ? last.id : null;
  }

  hasNextPage(): boolean {
    return this.nextPageCursor !== null;
  }

  /** Fetch the next page, or `null` when there is none. */
  async nextPage(): Promise<Page<T> | null> {
    const cursor = this.nextPageCursor;
    return cursor ? this.fetcher(cursor) : null;
  }

  async *[Symbol.asyncIterator](): AsyncIterator<T> {
    // eslint-disable-next-line @typescript-eslint/no-this-alias
    let page: Page<T> | null = this;
    while (page) {
      for (const item of page.data) yield item;
      page = await page.nextPage();
    }
  }
}

/**
 * Returned by every `list()` method. `await` it for the first page, or iterate it with
 * `for await (const item of paymesh.payments.list())` to auto-page through every item.
 * The request is sent lazily on first use.
 */
export class PagePromise<T> implements PromiseLike<Page<T>>, AsyncIterable<T> {
  private promise: Promise<Page<T>> | undefined;

  constructor(private readonly load: () => Promise<Page<T>>) {}

  private get first(): Promise<Page<T>> {
    this.promise ??= this.load();
    return this.promise;
  }

  then<R1 = Page<T>, R2 = never>(
    onfulfilled?: ((value: Page<T>) => R1 | PromiseLike<R1>) | null,
    onrejected?: ((reason: unknown) => R2 | PromiseLike<R2>) | null,
  ): Promise<R1 | R2> {
    return this.first.then(onfulfilled, onrejected);
  }

  catch<R = never>(onrejected?: ((reason: unknown) => R | PromiseLike<R>) | null): Promise<Page<T> | R> {
    return this.first.catch(onrejected);
  }

  finally(onfinally?: (() => void) | null): Promise<Page<T>> {
    return this.first.finally(onfinally);
  }

  async *[Symbol.asyncIterator](): AsyncIterator<T> {
    const page = await this.first;
    yield* page;
  }

  /** Collect items across pages into an array (stops after `limit` items; default 10 000). */
  async toArray(options: { limit?: number } = {}): Promise<T[]> {
    const limit = options.limit ?? 10_000;
    const out: T[] = [];
    if (limit <= 0) return out;
    for await (const item of this) {
      out.push(item);
      if (out.length >= limit) break;
    }
    return out;
  }
}

/** Build a lazily-evaluated, auto-paging list call. */
export function paginate<T>(
  client: ApiClient,
  path: string,
  params: object | undefined,
  options: RequestOptions | undefined,
): PagePromise<T> {
  const base = { ...(params ?? {}) } as Record<string, unknown>;
  const fetchPage = async (cursor?: string): Promise<Page<T>> => {
    const query = cursor ? { ...base, starting_after: cursor } : base;
    const env = await client.request<ListEnvelope<T>>({ method: "GET", path, query }, options);
    return new Page<T>(env, (next) => fetchPage(next));
  };
  return new PagePromise<T>(() => fetchPage());
}
