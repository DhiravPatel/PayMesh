package api_test

import (
	"context"
	"io/fs"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/paymesh/paymesh/internal/api"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/migrations"
)

// During a rolling upgrade the database is ahead of the old replicas: they stay ready.
func TestReadyWhenTheDatabaseIsAhead(t *testing.T) {
	d := testdb.New(t)
	first, err := fs.ReadFile(migrations.FS, "0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	for newest, want := range map[string]int{"0001_init.sql": 200, "9999_next.sql": 503} {
		s, err := api.New(api.Config{DB: d, Migrations: fstest.MapFS{newest: {Data: first}}, DisableRequestLogs: true})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/health/ready", nil))
		s.Close(context.Background())
		if w.Code != want {
			t.Errorf("a build that knows %s: %d, want %d", newest, w.Code, want)
		}
	}
}
