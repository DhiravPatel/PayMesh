package connections

import (
	"context"
	"sort"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Object is the provider_connection API object (IMPLEMENTATION_NOTES §6). It never contains
// credential values.
type Object struct {
	ID                    string                                 `json:"id"`
	Object                string                                 `json:"object"`
	Provider              string                                 `json:"provider"`
	DisplayName           string                                 `json:"display_name"`
	Environment           string                                 `json:"environment"`
	Status                string                                 `json:"status"`
	EnabledMethods        []string                               `json:"enabled_methods"`
	EnabledFlows          map[string][]string                    `json:"enabled_flows,omitempty"` // only methods restricted to some flows
	Currencies            []string                               `json:"currencies"`
	Limits                map[sdk.MethodType]routing.AmountLimit `json:"limits"`
	Fees                  []routing.FeeRule                      `json:"fees"`
	Settings              map[string]any                         `json:"settings"`
	Maintenance           []routing.Window                       `json:"maintenance"`
	RoutingOrder          int                                    `json:"routing_order"`
	AllowExperimental     bool                                   `json:"allow_experimental"`
	CredentialFingerprint string                                 `json:"credential_fingerprint"`
	// CredentialFields lists the configured credential names (never values).
	CredentialFields  []string   `json:"credential_fields"`
	CredentialsStatus string     `json:"credentials_status"`
	WebhookURL        string     `json:"webhook_url"`
	Adapter           AdapterRef `json:"adapter"`
	ConfigVersion     int        `json:"config_version"`
	// VerifiedAt is when the connection passed its last check (GET .../verification); absent
	// until every check has passed.
	VerifiedAt *stamp.Time `json:"verified_at,omitempty"`
	DisabledAt *stamp.Time `json:"disabled_at,omitempty"`
	CreatedAt  stamp.Time  `json:"created_at"`
	UpdatedAt  stamp.Time  `json:"updated_at"`
	Livemode   bool        `json:"livemode"`
}

// AdapterRef identifies the adapter behind a connection.
type AdapterRef struct {
	Code     string `json:"code"`
	Version  string `json:"version"`
	Maturity string `json:"maturity"`
}

// render builds the API object; fields are the configured credential names.
func (s *Service) render(c *registry.Conn, fields []string) Object {
	o := Object{ID: c.ID, Object: "provider_connection", Provider: c.AdapterCode, DisplayName: c.DisplayName,
		Environment: string(c.Environment), Status: c.Status, EnabledMethods: []string{}, Currencies: c.Currencies,
		Limits: c.Limits, Fees: c.Fees, Settings: c.Settings, Maintenance: c.Maintenance, RoutingOrder: c.RoutingOrder,
		AllowExperimental: c.AllowExperimental, CredentialFingerprint: c.CredentialFingerprint, CredentialFields: fields,
		CredentialsStatus: c.CredentialsStatus, WebhookURL: s.reg.NotifyURL(c), Adapter: AdapterRef{Code: c.AdapterCode},
		ConfigVersion: c.ConfigVersion, DisabledAt: stamp.Ptr(utc(c.DisabledAt)), CreatedAt: stamp.At(c.CreatedAt.UTC()), UpdatedAt: stamp.At(c.UpdatedAt.UTC()),
		Livemode: c.Environment == sdk.EnvLive}
	for m, flows := range c.EnabledMethods {
		o.EnabledMethods = append(o.EnabledMethods, string(m))
		if len(flows) > 0 {
			if o.EnabledFlows == nil {
				o.EnabledFlows = map[string][]string{}
			}
			o.EnabledFlows[string(m)] = flows
		}
	}
	sort.Strings(o.EnabledMethods)
	if o.Currencies == nil {
		o.Currencies = []string{}
	}
	if o.Limits == nil {
		o.Limits = map[sdk.MethodType]routing.AmountLimit{}
	}
	if o.Fees == nil {
		o.Fees = []routing.FeeRule{}
	}
	if o.Maintenance == nil {
		o.Maintenance = []routing.Window{}
	}
	if o.CredentialFields == nil {
		o.CredentialFields = []string{}
	}
	if c.Adapter != nil {
		o.Adapter.Version, o.Adapter.Maturity = c.Adapter.Info.Version, string(c.Adapter.Info.Maturity)
	}
	return o
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// object renders one connection inside a transaction (credential field names come from the
// vault metadata, never from secret values).
func (s *Service) object(ctx context.Context, tx db.Tx, c *registry.Conn) (Object, error) {
	fields, err := s.vault.SecretFields(ctx, tx, registry.SecretRef(c))
	if err != nil {
		return Object{}, err
	}
	v, err := s.verification(ctx, tx, c)
	if err != nil {
		return Object{}, err
	}
	o := s.render(c, fields)
	o.VerifiedAt = v.VerifiedAt
	return o, nil
}

// fresh reloads a connection after a committed change and renders it.
func (s *Service) fresh(ctx context.Context, sc db.Scope, id string) (Object, error) {
	var o Object
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		c, err := s.loadTx(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		o, err = s.object(ctx, tx, c)
		return err
	})
	return o, err
}
