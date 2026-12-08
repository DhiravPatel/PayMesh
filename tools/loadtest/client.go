package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// recorder keeps every duration of every operation.
type recorder struct {
	mu    sync.Mutex
	ms    map[string][]float64
	codes map[string]map[string]int
}

type opStats struct {
	Count int            `json:"count"`
	P50   float64        `json:"p50_ms"`
	P95   float64        `json:"p95_ms"`
	P99   float64        `json:"p99_ms"`
	Max   float64        `json:"max_ms"`
	Codes map[string]int `json:"codes"`
}

func newRecorder() *recorder {
	return &recorder{ms: map[string][]float64{}, codes: map[string]map[string]int{}}
}

func (r *recorder) add(op, code string, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ms[op] = append(r.ms[op], float64(d.Microseconds())/1000)
	if r.codes[op] == nil {
		r.codes[op] = map[string]int{}
	}
	r.codes[op][code]++
}

func (r *recorder) stats() map[string]opStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]opStats{}
	for op, v := range r.ms {
		slices.Sort(v)
		out[op] = opStats{Count: len(v), P50: percentile(v, 50), P95: percentile(v, 95), P99: percentile(v, 99), Max: v[len(v)-1], Codes: r.codes[op]}
	}
	return out
}

// percentile of sorted values (nearest rank).
func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	return sorted[min(max(i, 0), len(sorted)-1)]
}

type client struct {
	http *http.Client
	base string
	rec  *recorder
}

func newClient(base string, conns int) *client {
	t := &http.Transport{MaxIdleConns: conns, MaxIdleConnsPerHost: conns, IdleConnTimeout: 90 * time.Second}
	return &client{http: &http.Client{Transport: t, Timeout: 60 * time.Second}, base: base, rec: newRecorder()}
}

func token() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// call sends one API request, records it under op (unless empty) and decodes a 2xx answer.
func (c *client) call(ctx context.Context, op, key, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("User-Agent", "paymesh-loadtest")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set("Idempotency-Key", token())
	}
	return c.do(op, req, out)
}

func (c *client) do(op string, req *http.Request, out any) (int, error) {
	start := time.Now()
	res, err := c.http.Do(req)
	if err != nil {
		if op != "" && req.Context().Err() == nil {
			c.rec.add(op, "error", time.Since(start))
		}
		return 0, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if op != "" {
		c.rec.add(op, strconv.Itoa(res.StatusCode), time.Since(start))
	}
	if err != nil {
		return res.StatusCode, err
	}
	if res.StatusCode >= 300 {
		return res.StatusCode, fmt.Errorf("%s %s: %d %.300s", req.Method, req.URL.Path, res.StatusCode, b)
	}
	if out != nil {
		return res.StatusCode, json.Unmarshal(b, out)
	}
	return res.StatusCode, nil
}

// scrape reads /metrics and adds up the series of each name; with labels, name{...} too.
func (c *client) scrape(ctx context.Context, url string) (map[string]float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if t := os.Getenv("PAYMESH_METRICS_TOKEN"); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, res.Status)
	}
	return parseMetrics(res.Body)
}

func parseMetrics(r io.Reader) (map[string]float64, error) {
	out := map[string]float64{}
	s := bufio.NewScanner(r)
	for s.Scan() {
		line := s.Text()
		i := strings.LastIndexByte(line, ' ')
		if line == "" || line[0] == '#' || i < 0 {
			continue
		}
		v, err := strconv.ParseFloat(line[i+1:], 64)
		if err != nil {
			continue
		}
		series := line[:i]
		out[series] += v
		if j := strings.IndexByte(series, '{'); j > 0 {
			out[series[:j]] += v
		}
	}
	return out, s.Err()
}

func sign(secret, ts string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	return "v1=" + hex.EncodeToString(m.Sum(nil))
}
