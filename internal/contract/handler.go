package contract

import (
	"bytes"
	"io"
	"net/http"
	"strings"

	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
)

// Handler serves h and checks every exchange (see Check). Modules tested without the API server's
// middleware get a request id, which the error envelope requires. Event streams are not checked.
func Handler(t TB, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Helper()
		if httpx.RequestID(r.Context()) == "" {
			r = r.WithContext(httpx.WithRequestID(r.Context(), ids.New(ids.Request)))
		}
		var body []byte
		if r.Body != nil && !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
			body, _ = io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		rec := &recorder{ResponseWriter: w}
		method, target := r.Method, r.URL.String()
		h.ServeHTTP(rec, r)
		ct := rec.Header().Get("Content-Type")
		if strings.HasPrefix(ct, "text/event-stream") {
			return
		}
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		Check(t, Exchange{Method: method, Target: target, Request: body, Status: rec.status, ContentType: ct, Response: rec.body.Bytes()})
	})
}

type recorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	r.body.Write(p)
	return r.ResponseWriter.Write(p)
}

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
