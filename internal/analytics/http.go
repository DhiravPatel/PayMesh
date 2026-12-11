package analytics

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
)

// Routes registers the analytics admin API (04 §4.11.6).
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/analytics/overview", s.handleOverview)
	httpx.Route(m, "GET /v1/admin/analytics/summary", s.handleSummary)
	httpx.Route(m, "GET /v1/admin/analytics/timeseries", s.handleTimeseries)
	httpx.Route(m, "GET /v1/admin/analytics/revenue", s.handleRevenue)
	httpx.Route(m, "GET /v1/admin/analytics/breakdown", s.handleBreakdown)
	httpx.Route(m, "GET /v1/admin/analytics/customers", s.handleCustomers)
	httpx.Route(m, "GET /v1/admin/analytics/funnel", s.handleFunnel)
}

// businessParams reads from/to (default: the last 30 days), currency, interval and, where maxLimit is
// not 0, limit.
func (s *Service) businessParams(r *http.Request, maxLimit int) (BusinessParams, error) {
	from, to, err := s.window(r, 30*24*time.Hour)
	if err != nil {
		return BusinessParams{}, err
	}
	q := r.URL.Query()
	p := BusinessParams{From: from, To: to, Currency: strings.ToUpper(q.Get("currency")), Interval: q.Get("interval")}
	if p.Currency != "" && (len(p.Currency) != 3 || strings.Trim(p.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "") {
		return p, apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
	}
	if v := q.Get("limit"); v != "" && maxLimit > 0 {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxLimit {
			return p, apierr.Invalid("limit", "limit must be between 1 and %d", maxLimit)
		}
		p.Limit = n
	}
	return p, checkRange(p.From, p.To)
}

func (s *Service) handleRevenue(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	p, err := s.businessParams(r, 0)
	if err != nil {
		return err
	}
	out, err := s.Revenue(r.Context(), httpx.Scope(r), p)
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func (s *Service) handleBreakdown(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	p, err := s.businessParams(r, 100)
	if err != nil {
		return err
	}
	d := r.URL.Query().Get("dimension")
	if d == "" {
		d = "method"
	}
	out, err := s.Breakdown(r.Context(), httpx.Scope(r), d, p)
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func (s *Service) handleCustomers(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	p, err := s.businessParams(r, 100)
	if err != nil {
		return err
	}
	out, err := s.Customers(r.Context(), httpx.Scope(r), p)
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func (s *Service) handleFunnel(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	p, err := s.businessParams(r, 0)
	if err != nil {
		return err
	}
	out, err := s.Funnel(r.Context(), httpx.Scope(r), p.From, p.To)
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func (s *Service) handleOverview(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	o, err := s.Overview(r.Context(), httpx.Scope(r))
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

// filters reads connection_id, method and currency.
func filters(r *http.Request) (conn, method, cur string, err error) {
	q := r.URL.Query()
	conn, method, cur = q.Get("connection_id"), q.Get("method"), strings.ToUpper(q.Get("currency"))
	if conn != "" && !ids.Valid(conn, ids.Connection) {
		return "", "", "", apierr.Invalid("connection_id", "connection_id must be a connection id")
	}
	if len(method) > 40 {
		return "", "", "", apierr.Invalid("method", "unknown method")
	}
	if cur != "" && len(cur) != 3 {
		return "", "", "", apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
	}
	return conn, method, cur, nil
}

// window reads from/to (RFC 3339 or unix seconds), defaulting to the last def.
func (s *Service) window(r *http.Request, def time.Duration) (time.Time, time.Time, error) {
	from, to, err := httpx.TimeRange(r, "created")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	now := s.now().UTC()
	if to == nil {
		to = &now
	}
	if from == nil {
		f := to.Add(-def)
		from = &f
	}
	if !to.After(*from) {
		return time.Time{}, time.Time{}, apierr.Invalid("to", "to must be after from")
	}
	return *from, *to, nil
}

func (s *Service) handleSummary(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	from, to, err := s.window(r, 7*24*time.Hour)
	if err != nil {
		return err
	}
	if to.Sub(from) > 800*24*time.Hour {
		return apierr.Invalid("from", "the range covers at most 800 days")
	}
	conn, method, cur, err := filters(r)
	if err != nil {
		return err
	}
	groupBy := []string{"connection", "method"}
	if v := r.URL.Query().Get("group_by"); v != "" {
		groupBy = nil
		for _, g := range strings.Split(v, ",") {
			g = strings.TrimSpace(g)
			if g == "" {
				continue
			}
			if !slices.Contains(GroupKeys, g) {
				return apierr.Invalid("group_by", "group_by accepts connection, method and currency")
			}
			groupBy = append(groupBy, g)
		}
	}
	out, err := s.Summary(r.Context(), httpx.Scope(r), SummaryParams{From: from, To: to, GroupBy: groupBy, ConnectionID: conn,
		Method: method, Currency: cur})
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func (s *Service) handleTimeseries(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	q := r.URL.Query()
	metric, interval := q.Get("metric"), q.Get("interval")
	if metric == "" {
		metric = "success_rate"
	}
	if interval == "" {
		interval = "hour"
	}
	if _, ok := intervalMax[interval]; !ok {
		return apierr.Invalid("interval", "interval must be minute, hour or day")
	}
	from, to, err := s.window(r, DefaultRange(interval))
	if err != nil {
		return err
	}
	conn, method, cur, err := filters(r)
	if err != nil {
		return err
	}
	out, err := s.Timeseries(r.Context(), httpx.Scope(r), TimeseriesParams{Metric: metric, Interval: interval, From: from, To: to,
		ConnectionID: conn, Method: method, Currency: cur})
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}
