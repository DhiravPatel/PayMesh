package io.paymesh;

import io.paymesh.net.ApiResponse;
import java.util.Collections;
import java.util.Iterator;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.function.Function;

/**
 * One page of a cursor-paginated list ({@code {object:"list", data, has_more, next_cursor}}).
 * {@link #autoPagingIterable()} walks every item, fetching later pages lazily with
 * {@code starting_after=<next_cursor>}.
 */
public final class PagedList<T> implements Iterable<T> {
  private final List<T> data;
  private final boolean hasMore;
  private final String nextCursor;
  private final ApiResponse lastResponse;
  private final Function<String, PagedList<T>> fetchNext;

  public PagedList(List<T> data, boolean hasMore, String nextCursor, ApiResponse lastResponse, Function<String, PagedList<T>> fetchNext) {
    this.data = Collections.unmodifiableList(data);
    this.hasMore = hasMore;
    this.nextCursor = nextCursor;
    this.lastResponse = lastResponse;
    this.fetchNext = fetchNext;
  }

  public List<T> getData() {
    return data;
  }

  public boolean hasMore() {
    return hasMore;
  }

  /** Cursor for the next page ({@code next_cursor}), or null. */
  public String getNextCursor() {
    return nextCursor;
  }

  public ApiResponse getLastResponse() {
    return lastResponse;
  }

  /** Items of this page only. */
  @Override
  public Iterator<T> iterator() {
    return data.iterator();
  }

  /** Fetches the next page, or returns null when there is none. */
  public PagedList<T> nextPage() {
    if (!hasMore || nextCursor == null || fetchNext == null) {
      return null;
    }
    return fetchNext.apply(nextCursor);
  }

  /** Every item across all pages (pages are fetched on demand). */
  public Iterable<T> autoPagingIterable() {
    return () -> new Iterator<T>() {
      private PagedList<T> page = PagedList.this;
      private Iterator<T> it = page.data.iterator();

      @Override
      public boolean hasNext() {
        while (!it.hasNext()) {
          PagedList<T> next = page.nextPage();
          if (next == null) {
            return false;
          }
          page = next;
          it = next.data.iterator();
        }
        return true;
      }

      @Override
      public T next() {
        if (!hasNext()) {
          throw new NoSuchElementException();
        }
        return it.next();
      }
    };
  }
}
