package paymesh

import (
	"context"
	"testing"
)

const goLiveJSON = `{"object":"go_live_report","ready":false,"status":"not_ready","passed":1,"warnings":0,"failed":1,
"items":[{"id":"public_url","group":"instance","title":"Public address","status":"fail","message":"Not https."},
{"id":"connections_checked","group":"providers","title":"Connection check","status":"pass","message":"Every live connection passed.","fix":"/providers",
"objects":[{"id":"conn_1","name":"Stripe","status":"pass"}]}],
"checklist_url":"https://example.com/checklist","checked_at":"2026-12-22T10:00:00.000Z"}`

func TestGoLiveReport(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: goLiveJSON})
	c, _ := testClient(f.URL)
	r, err := c.Admin.GoLive.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := f.reqs()[0]; got.Method != "GET" || got.Path != "/v1/admin/go_live" {
		t.Fatalf("request: %+v", got)
	}
	if r.Ready || r.Status != "not_ready" || len(r.Items) != 2 || r.Items[0].Fix != "" || r.Items[1].Objects[0].ID != "conn_1" || r.CheckedAt.IsZero() {
		t.Fatalf("report: %+v", r)
	}
}
