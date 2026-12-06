package api

import (
	"errors"
	"net/http"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

func (s *Server) customerRoutes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/customers", s.createCustomer)
	httpx.Route(m, "GET /v1/customers", s.listCustomers)
	httpx.Route(m, "GET /v1/customers/{id}", s.getCustomer)
	httpx.Route(m, "PATCH /v1/customers/{id}", s.updateCustomer)
	httpx.Route(m, "DELETE /v1/customers/{id}", s.deleteCustomer)
	httpx.Route(m, "GET /v1/customers/{id}/payment_methods", s.listPaymentMethods)
	httpx.Route(m, "DELETE /v1/customers/{id}/payment_methods/{pmt_id}", s.detachPaymentMethod)
}

type customerRequest struct {
	Name      *string           `json:"name"`
	Email     *string           `json:"email"`
	Phone     *string           `json:"phone"`
	Reference *string           `json:"reference"`
	Metadata  map[string]string `json:"metadata"`
}

func (c customerRequest) params() customers.Params {
	return customers.Params{Name: c.Name, Email: c.Email, Phone: c.Phone, Reference: c.Reference, Metadata: c.Metadata}
}

// showPII reports whether unmasked personal data is returned: expand[]=customer_pii with the
// customers:read_pii scope (09 §9.6).
func showPII(r *http.Request) (bool, error) {
	if !httpx.Expand(r)["customer_pii"] {
		return false, nil
	}
	if err := httpx.Require(r, auth.ScopeCustomersPII); err != nil {
		return false, err
	}
	return true, nil
}

func customerErr(err error, id string) error {
	if errors.Is(err, customers.ErrNotFound) {
		return apierr.Missing("customer", id)
	}
	return err
}

func (s *Server) createCustomer(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeCustomersWrite); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	var req customerRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	full, err := showPII(r)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var c *customers.Customer
	err = s.cfg.DB.Tenant(r.Context(), sc, func(tx db.Tx) error {
		var err error
		c, err = s.cfg.Customers.Create(r.Context(), tx, sc, req.params())
		return err
	})
	if err != nil {
		return err
	}
	httpx.Created(w, c.Render(full))
	return nil
}

func (s *Server) getCustomer(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeCustomersRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "cus_")
	if err != nil {
		return err
	}
	full, err := showPII(r)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var c *customers.Customer
	err = s.cfg.DB.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		var err error
		c, err = s.cfg.Customers.Get(r.Context(), tx, sc, id)
		return err
	})
	if err != nil {
		return customerErr(err, id)
	}
	httpx.OK(w, c.Render(full))
	return nil
}

func (s *Server) listCustomers(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeCustomersRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	full, err := showPII(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := customers.ListFilter{Email: q.Get("email"), Phone: q.Get("phone"), Reference: q.Get("reference"),
		Limit: pg.Limit, StartingAfter: pg.StartingAfter}
	sc := httpx.Scope(r)
	var list []*customers.Customer
	var more bool
	err = s.cfg.DB.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		var err error
		list, more, err = s.cfg.Customers.List(r.Context(), tx, sc, f)
		return err
	})
	if err != nil {
		return err
	}
	out := make([]customers.Object, 0, len(list))
	for _, c := range list {
		out = append(out, c.Render(full))
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

func (s *Server) updateCustomer(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeCustomersWrite); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "cus_")
	if err != nil {
		return err
	}
	var req customerRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Name == nil && req.Email == nil && req.Phone == nil && req.Reference == nil && req.Metadata == nil {
		return apierr.New("invalid_request", "send at least one field to update")
	}
	full, err := showPII(r)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var c *customers.Customer
	err = s.cfg.DB.Tenant(r.Context(), sc, func(tx db.Tx) error {
		var err error
		if c, err = s.cfg.Customers.Update(r.Context(), tx, sc, id, req.params()); err != nil {
			return err
		}
		// Field names only: the audit log never holds the personal data itself.
		var fields []string
		for name, set := range map[string]bool{"name": req.Name != nil, "email": req.Email != nil, "phone": req.Phone != nil,
			"reference": req.Reference != nil, "metadata": req.Metadata != nil} {
			if set {
				fields = append(fields, name)
			}
		}
		return auditTx(r.Context(), tx, r, "customer.updated", "customer", id, map[string]any{"fields": fields})
	})
	if err != nil {
		return customerErr(err, id)
	}
	httpx.OK(w, c.Render(full))
	return nil
}

// deleteCustomer anonymises the customer (09 §9.6); payments are retained. The response is
// the anonymised customer (IMPLEMENTATION_NOTES §8).
func (s *Server) deleteCustomer(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeCustomersWrite); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "cus_")
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var c *customers.Customer
	err = s.cfg.DB.Tenant(r.Context(), sc, func(tx db.Tx) error {
		var err error
		if c, err = s.cfg.Customers.Anonymise(r.Context(), tx, sc, id); err != nil {
			return err
		}
		return auditTx(r.Context(), tx, r, "customer.anonymised", "customer", id, nil)
	})
	if err != nil {
		return customerErr(err, id)
	}
	httpx.OK(w, c.Render(false))
	return nil
}

func (s *Server) listPaymentMethods(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeCustomersRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "cus_")
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var toks []customers.Token
	err = s.cfg.DB.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		if _, err := s.cfg.Customers.Get(r.Context(), tx, sc, id); err != nil {
			return err
		}
		var err error
		toks, err = s.cfg.Customers.Tokens(r.Context(), tx, sc, id)
		return err
	})
	if err != nil {
		return customerErr(err, id)
	}
	httpx.List(w, toks, false, "")
	return nil
}

func (s *Server) detachPaymentMethod(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeCustomersWrite); err != nil {
		return err
	}
	if _, err := requireMerchant(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", "cus_")
	if err != nil {
		return err
	}
	pmt, err := httpx.IDParam(r, "pmt_id", "pmt_")
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	err = s.cfg.DB.Tenant(r.Context(), sc, func(tx db.Tx) error {
		if err := s.cfg.Customers.DetachToken(r.Context(), tx, sc, id, pmt); err != nil {
			return err
		}
		return auditTx(r.Context(), tx, r, "payment_method.detached", "payment_method", pmt, map[string]any{"customer_id": id})
	})
	if errors.Is(err, customers.ErrNotFound) {
		return apierr.Missing("payment_method", pmt)
	}
	if err != nil {
		return err
	}
	httpx.OK(w, deleted{ID: pmt, Object: "payment_method", Deleted: true})
	return nil
}
