package paymesh

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// ListParams are the cursor pagination parameters shared by every list endpoint.
type ListParams struct {
	// Limit is the page size (1-100, server default 20).
	Limit int `query:"limit"`
	// StartingAfter is the cursor (an object ID or a previous next_cursor).
	StartingAfter string `query:"starting_after"`
}

// List is one page of a list endpoint:
// {"object":"list","data":[...],"has_more":bool,"next_cursor":string|null}.
type List[T any] struct {
	Object     string `json:"object"`
	Data       []T    `json:"data"`
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor,omitempty"`

	lastID string
}

// UnmarshalJSON decodes a page and remembers the last item's ID (used as the
// cursor when the server omits next_cursor).
func (l *List[T]) UnmarshalJSON(b []byte) error {
	var raw struct {
		Object     string            `json:"object"`
		Data       []json.RawMessage `json:"data"`
		HasMore    bool              `json:"has_more"`
		NextCursor *string           `json:"next_cursor"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	l.Object, l.HasMore = raw.Object, raw.HasMore
	l.NextCursor = ""
	if raw.NextCursor != nil {
		l.NextCursor = *raw.NextCursor
	}
	l.Data = make([]T, len(raw.Data))
	for i, item := range raw.Data {
		if err := json.Unmarshal(item, &l.Data[i]); err != nil {
			return err
		}
	}
	l.lastID = ""
	if n := len(raw.Data); n > 0 {
		var idOnly struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw.Data[n-1], &idOnly) == nil {
			l.lastID = idOnly.ID
		}
	}
	return nil
}

// cursor returns the starting_after value for the next page, or "" when done.
func (l *List[T]) cursor() string {
	if !l.HasMore {
		return ""
	}
	if l.NextCursor != "" {
		return l.NextCursor
	}
	return l.lastID
}

// Iter is an auto-paging iterator over every item of a list endpoint, fetching
// pages lazily:
//
//	it := client.Payments.Iter(ctx, &paymesh.PaymentListParams{Status: paymesh.PaymentStatusSucceeded})
//	for it.Next() {
//	    p := it.Current()
//	}
//	if err := it.Err(); err != nil { ... }
type Iter[T any] struct {
	ctx   context.Context
	fetch func(ctx context.Context, cursor string) (*List[T], error)

	page    *List[T]
	idx     int
	cur     T
	err     error
	started bool
}

func newIter[T any](ctx context.Context, fetch func(ctx context.Context, cursor string) (*List[T], error)) *Iter[T] {
	if ctx == nil {
		ctx = context.Background()
	}
	return &Iter[T]{ctx: ctx, fetch: fetch}
}

// Next advances to the next item, fetching the next page when needed. It returns
// false when the list is exhausted or an error occurred (see Err).
func (it *Iter[T]) Next() bool {
	if it.err != nil {
		return false
	}
	for {
		if it.page != nil && it.idx < len(it.page.Data) {
			it.cur = it.page.Data[it.idx]
			it.idx++
			return true
		}
		cursor := ""
		if it.started {
			if it.page == nil {
				return false
			}
			cursor = it.page.cursor()
			if cursor == "" {
				return false
			}
		}
		it.started = true
		page, err := it.fetch(it.ctx, cursor)
		if err != nil {
			it.err = err
			return false
		}
		it.page, it.idx = page, 0
		if len(page.Data) == 0 && page.cursor() == "" {
			return false
		}
	}
}

// Current returns the item at the iterator's position.
func (it *Iter[T]) Current() T { return it.cur }

// Err returns the first error encountered while paging.
func (it *Iter[T]) Err() error { return it.err }

// Page returns the most recently fetched page (nil before the first Next).
func (it *Iter[T]) Page() *List[T] { return it.page }

// All drains the iterator into a slice.
func (it *Iter[T]) All() ([]T, error) {
	var out []T
	for it.Next() {
		out = append(out, it.Current())
	}
	return out, it.Err()
}

// getList fetches one page.
func getList[T any](ctx context.Context, c *Client, path string, q url.Values, opts []RequestOption) (*List[T], error) {
	out := &List[T]{}
	if err := c.call(ctx, http.MethodGet, path, q, nil, out, opts); err != nil {
		return nil, err
	}
	return out, nil
}

// iterList builds an auto-paging iterator for path with base query q.
func iterList[T any](ctx context.Context, c *Client, path string, q url.Values, opts []RequestOption) *Iter[T] {
	return newIter(ctx, func(ctx context.Context, cursor string) (*List[T], error) {
		pq := url.Values{}
		for k, v := range q {
			pq[k] = append([]string(nil), v...)
		}
		if cursor != "" {
			pq.Set("starting_after", cursor)
		}
		return getList[T](ctx, c, path, pq, opts)
	})
}
