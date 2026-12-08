package httpx

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTimeRangeBounds(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	us := time.Microsecond
	for q, want := range map[string][2]time.Duration{ // offsets from at; -1h: no bound
		"created[gte]=2026-12-01T10:00:00Z":                                   {0, -time.Hour},
		"created[gt]=2026-12-01T10:00:00Z":                                    {us, -time.Hour},
		"created[lt]=2026-12-01T10:00:00Z":                                    {-time.Hour, -us},
		"created[lte]=1796119200":                                             {-time.Hour, 0},
		"created[gt]=2026-12-01T10:00:00Z&created[lt]=2026-12-01T10:00:01Z":   {us, time.Second - us},
		"created[gte]=2026-12-01T10:00:00Z&created[lte]=2026-12-01T10:00:00Z": {0, 0},
	} {
		from, to, err := TimeRange(httptest.NewRequest("GET", "/x?"+strings.NewReplacer("[", "%5B", "]", "%5D").Replace(q), nil), "created")
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		for i, got := range []*time.Time{from, to} {
			if want[i] == -time.Hour {
				if got != nil {
					t.Errorf("%s: bound %d is %s, want none", q, i, got)
				}
			} else if got == nil || !got.Equal(at.Add(want[i])) {
				t.Errorf("%s: bound %d is %v, want %s", q, i, got, at.Add(want[i]))
			}
		}
	}
	if _, _, err := TimeRange(httptest.NewRequest("GET", "/x?created%5Blt%5D=yesterday", nil), "created"); err == nil {
		t.Error("created[lt]=yesterday accepted")
	}
}

func TestListShort(t *testing.T) {
	for q, want := range map[string]string{
		"":                         `["a","b","c"] false`,
		"limit=2":                  `["a","b"] true b`,
		"limit=2&starting_after=b": `["c"] false`,
		"limit=3":                  `["a","b","c"] false`,
		"starting_after=c":         `[] false`,
		"starting_after=x":         "error",
		"limit=0":                  "error",
	} {
		w := httptest.NewRecorder()
		got := "error"
		if err := ListShort(w, httptest.NewRequest("GET", "/x?"+q, nil), []string{"a", "b", "c"}, func(s string) string { return s }); err == nil {
			var page struct {
				Data       json.RawMessage `json:"data"`
				HasMore    bool            `json:"has_more"`
				NextCursor string          `json:"next_cursor"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			more := "false"
			if page.HasMore {
				more = "true " + page.NextCursor
			}
			got = string(page.Data) + " " + more
		}
		if got != want {
			t.Errorf("?%s: %s, want %s", q, got, want)
		}
	}
}
