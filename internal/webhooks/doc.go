// Package webhooks is PayMesh's webhook engine (spec chapter 07): inbound provider webhooks,
// outbound merchant webhooks, the events API and webhook endpoint administration.
//
// # Inbound (07 §7.1)
//
// POST /hooks/{provider_code}/{connection_id} reads at most 1 MiB, locates the connection
// (unknown, provider mismatch, adapter missing or disabled for more than 7 days → 404),
// verifies the signature with the current webhook secret and then with every previous secret
// still inside its rotation overlap (vault.GetSecretVersions + registry.WithCredential),
// dedupes on (connection_id, dedupe_key), stores body and headers encrypted with the tenant
// data key and enqueues a processing job, all before acknowledging. Invalid signatures get
// 401, a counter and a security log line without the body; nothing is stored.
//
// Adapters build the dedupe key from signed content only, so a replay with edited unsigned
// headers or fields is a duplicate. The retention purge keeps the key of a purged row as a
// tombstone for 400 days (inbound_webhook_tombstones), and a webhook whose signed time is
// older than that is acknowledged without being stored, so captured webhooks of providers
// without a signed delivery time cannot be replayed after the purge either.
//
// The JobInboundProcess worker calls the adapter's ParseWebhook and hands every non-ignored
// observation to Config.Apply. Parse errors are retried at most 5 times, then the row is
// 'failed'; observations for which Config.IsUnmatched reports true are retried for about 4 h,
// then the row is 'unmatched'; *jobs.RetryAfter from Apply reschedules without counting.
// SandboxDeliver runs the same pipeline for the sandbox adapter's simulated webhooks.
//
// # Outbound (07 §7.2)
//
// The JobDispatch pump claims undispatched outbox_events (FOR UPDATE SKIP LOCKED) and creates
// one webhook_deliveries row per matching active or paused endpoint in the same transaction.
// The JobDeliver pump claims due deliveries with a 60 s lease, at most max_concurrency (10)
// in flight per endpoint across replicas, best-effort ordered per object, and POSTs the event
// envelope signed with PayMesh-Signature (one v1= per valid secret during rotation). The
// client resolves DNS itself, rejects private/reserved/metadata addresses (unless
// Config.AllowPrivate; metadata stays blocked), dials the validated IP, never follows
// redirects and reads at most 64 KiB of the response (1 KiB redacted excerpt stored).
// Retries follow 07 §7.2.3 with ±20% jitter; after the last attempt the delivery is 'dead'
// (the DLQ). An endpoint failing for DisableAfter (3 days) without any success is disabled,
// its outstanding deliveries are dead-lettered, an audit event is written and
// Config.OnEndpointDisabled is called.
//
// # API
//
// Routes registers GET /v1/events, GET /v1/events/{id}, GET /v1/events/stream (SSE),
// POST /v1/admin/events/{id}/redeliver and the /v1/admin/webhook_endpoints family.
// HookRoutes registers the public inbound route separately because it must not pass through
// API-key authentication, idempotency or the 256 KiB API body limit.
//
// # Wiring
//
//	hooks := webhooks.New(webhooks.Config{
//		DB: d, Vault: v, Registry: reg,
//		Apply: func(ctx context.Context, c *registry.Conn, o sdk.Observation) error {
//			if o.Kind == sdk.ObsDispute {
//				return disputesSvc.ApplyObservation(ctx, c, o)
//			}
//			return engine.ApplyObservation(ctx, c, o)
//		},
//		IsUnmatched:       func(err error) bool { return errors.Is(err, payments.ErrUnmatched) },
//		AllowPrivate:      cfg.WebhookAllowPrivateNetworks,
//		MaxAttempts:       cfg.WebhookMaxAttempts,
//		InboundRetention:  cfg.InboundPayloadRetention,
//		Log:               log,
//	})
//	hooks.Routes(apiMux)   // behind authentication / idempotency / rate-limit middleware
//	hooks.HookRoutes(mux)  // public, no API middleware
//	hooks.Register(runner) // worker mode
//	sandbox.SetHooks(hooks.SandboxDeliver, func(ctx context.Context, id string) (sdk.Connection, error) {
//		c, err := reg.GetAny(ctx, id)
//		if err != nil {
//			return sdk.Connection{}, err
//		}
//		return reg.SDKConn(c), nil
//	})
//	// /health/details: hooks.Stats(ctx); dashboard overview: hooks.Health(ctx, scope).
//	// Shutdown: hooks.Close() first, then drain the runner and shut the HTTP server down.
package webhooks
