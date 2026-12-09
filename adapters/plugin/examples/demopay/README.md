# DemoPay: an example adapter plugin in Python

This is an **example**. DemoPay is a made-up payment provider, so this plugin cannot take real money.
It shows that an out-of-process adapter can be written in a language other than Go, using only that
language's standard library. Copy it as a starting point for a real plugin. Read the
[plugins guide](../../../../docs/guides/plugins.md) for how PayMesh runs plugins, and the
[plugin protocol](../../../../docs/reference/plugin-protocol.md) for what goes over the wire.

| File | What it is |
|---|---|
| `demopay_plugin.py` | The plugin. It serves the protocol on the Unix socket PayMesh gives it, and calls DemoPay's REST API with `urllib`. |
| `manifest.yaml` | The adapter manifest. `GetInfo` sends it unchanged, and PayMesh validates it and pins its SHA-256. |
| `demopay_provider.py` | An in-memory mock of DemoPay's API. It handles orders, refunds and signed webhooks, and can inject faults for tests. |
| `test_demopay.py` | Tests. They start the mock and the plugin as separate processes, then talk to the plugin over its socket. |

What the plugin implements: `GetInfo`, `Health`, `GetCapabilities`, `ValidateCredentials`, `CreatePayment`
(card on the hosted page, which returns a `redirect` next action, and UPI intent, which returns a `upi_intent`
next action), `GetPayment`, `CreateRefund` (full or partial, more than one per payment), `GetRefund`,
`VerifyWebhook` and `ParseWebhook`. It implements none of the optional interfaces, so `implements` is `[]`.
Capture, mandates, disputes and the other optional methods answer `unsupported` with `reached_provider: no`.

It needs Python 3.10 or later and nothing outside the standard library.

## How PayMesh runs it

Add it to the plugins file (`PAYMESH_PLUGINS_FILE`):

```yaml
plugins:
  - code: demopay
    command: [python3, -I, demopay_plugin.py]   # -I: ignore PYTHON* variables and the user's site-packages
    dir: /opt/paymesh/plugins/demopay           # the plugin reads manifest.yaml from its own directory
    verify: /opt/paymesh/plugins/demopay/demopay_plugin.py   # pin the script, not the interpreter
    sha256: <paymesh plugin hash /opt/paymesh/plugins/demopay/demopay_plugin.py>
    manifest_sha256: <printed by paymesh plugin check>     # optional: pins manifest.yaml as well
    egress: proxy
```

`paymesh plugin check --file plugins.yaml` starts the plugin the same way `paymesh serve` does. It then checks
the handshake, the manifest, and that the capabilities match the interfaces the plugin implements.

When PayMesh launches the plugin, it sets `PAYMESH_PLUGIN_SOCKET`, `PAYMESH_PLUGIN_TOKEN` and
`PAYMESH_PLUGIN_LAUNCHED=1`, and keeps the plugin's stdin open. The plugin:

- listens on the socket with mode 0600 (it replaces a stale socket file, but never any other kind of file);
- answers `401` to a wrong token, `400` to another protocol version or an unreadable body, `404` to an
  unknown method and `413` to a body over 40 MiB, and answers everything else with HTTP 200 and a `result`
  or an `error`;
- uses the `base_url` setting only for **test** connections. Otherwise it calls `https://sandbox.demopay.example`
  (test) or `https://api.demopay.example` (live), the `egress_hosts` of its manifest. `urllib` follows
  `HTTPS_PROXY`, which PayMesh points at its egress proxy;
- gives up on the provider before the call's `deadline` (after at least 1 s and at most 30 s);
- exits on SIGTERM or SIGINT, or, when `PAYMESH_PLUGIN_LAUNCHED=1`, when stdin reaches end-of-file (which means
  PayMesh is gone);
- logs one line per call to stderr (method, connection id, outcome). It never logs credentials, the token
  or bodies.

To point a test connection at the mock, the connection needs `base_url` set to the mock's URL and
`egress: direct`. The egress proxy only opens HTTPS connections to the manifest's hosts, so it refuses
a plain-HTTP mock on localhost.

### Running it by hand

Without `PAYMESH_PLUGIN_LAUNCHED` the plugin ignores stdin, so it runs from a shell or as a sidecar on a socket
you choose (listed in the plugins file with `socket:` and `token_file:`):

```sh
PAYMESH_PLUGIN_SOCKET=/tmp/demopay.sock PAYMESH_PLUGIN_TOKEN=0123456789abcdef0123 python3 -I demopay_plugin.py
```

`--sidecar` ignores stdin even when the variable is set. Then call it, for example with curl:

```sh
curl --unix-socket /tmp/demopay.sock -H 'Authorization: Bearer 0123456789abcdef0123' \
  -H 'PayMesh-Plugin-Protocol: 2' -d '{}' http://plugin/paymesh.adapter.v2/GetInfo
```

## The mock provider

```sh
python3 -I demopay_provider.py --port 0 --api-key dp_test_key --webhook-secret whsec_test
# listening http://127.0.0.1:54321
```

Every request needs `Authorization: Bearer <api key>`. The mock's API:

- `POST /v1/orders` (with an `Idempotency-Key` header) and `GET /v1/orders/<id>` or `?reference=<ref>`
- `POST /v1/orders/<id>/simulate` with `{"outcome": "paid"}` or `{"outcome": "failed"}`. This stands in for
  the customer, and sends a webhook signed with `DemoPay-Signature: t=<unix>,v1=<hex HMAC-SHA256 of "<t>.<body>">`
  to the order's `notify_url`.
- `POST /v1/refunds`, and `GET /v1/refunds/<id>` or `?reference=<ref>`
- `POST /v1/_faults` with `{"next": "500" | "429" | "timeout" | "garbage"}`, which breaks the next request.

See the docstring at the top of `demopay_provider.py` for the details.

## Tests

```sh
python3 -I adapters/plugin/examples/demopay/test_demopay.py     # from the repository root
python3 -I test_demopay.py                                       # or from this directory
```

The tests cover:

- the transport: token, protocol version, unknown methods, keep-alive and the socket's mode;
- the handshake and the capabilities;
- payments: redirect and UPI intent, idempotent resends, and a duplicate reference;
- a paid payment with its webhook (valid, tampered, wrong secret, outside the replay window, no secret),
  then status inquiries, partial refunds and an over-refund;
- a declined payment;
- provider failures and the reach each one reports: 500, 429, an unparseable 200, a timeout against the
  deadline, the provider down, and an unknown host;
- exiting on stdin end-of-file and on SIGTERM;
- that no credential appears in the plugin's log.
