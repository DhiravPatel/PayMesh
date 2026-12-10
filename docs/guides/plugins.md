# Adapter plugins

A plugin is a payment provider adapter that runs as **its own program**, outside the PayMesh process (spec
05 §5.6). Use one to add a provider without rebuilding PayMesh, to write an adapter in another language, or to
run third-party adapter code with less access than PayMesh itself has.

To PayMesh a plugin is an adapter like the built-in ones: merchants create connections for it in the dashboard
or through the API, routing and failover use it, and payments, refunds, webhooks and status inquiries go through
it. Only its transport differs.

| | Compiled-in adapter | Plugin |
|---|---|---|
| Language | Go | any |
| Ships with | the `paymesh` binary | its own file or container |
| Can read | everything the PayMesh process can: every connection's credentials, the master key, the database | the credentials of the connection being called, during the call |
| Egress allowed by | its HTTP client (cooperative) | PayMesh's egress proxy and your network |
| A crash | stops PayMesh | is a timeout; PayMesh restarts the plugin |

## How it works

1. At start, PayMesh reads the [plugins file](#the-plugins-file) named by `PAYMESH_PLUGINS_FILE`.
2. For each plugin it **checks the file** (its SHA-256 pin and signature), **starts it** with nothing of its own
   environment, and **shakes hands**: the plugin sends its [manifest](adapter-development.md#manifest) and the
   optional features it implements. PayMesh validates the manifest, checks its contract version and pinned hash,
   and registers the adapter under the manifest's code.
3. Every call carries the connection, **only the credentials the manifest declares**, and a deadline. The plugin
   must not keep the credentials.
4. Every 10 seconds PayMesh checks that the plugin answers. If it stops answering three times in a row, or its
   process ends, the plugin is **down**: its calls fail at once without reaching the provider, routing moves new
   payments to other connections, and PayMesh restarts it after 1 s, 2 s, 4 s … up to a minute (back to 1 s once it has stayed up a minute).
5. A payment whose call was in flight when the plugin died may have reached the provider, so it waits as
   `unknown` and PayMesh asks the provider for its status once the plugin is back. It is never charged twice.

Each replica runs its own copy of each plugin. The protocol is in [plugin protocol](../reference/plugin-protocol.md).

## The plugins file

```yaml
# /etc/paymesh/plugins.yaml (PAYMESH_PLUGINS_FILE=/etc/paymesh/plugins.yaml)
trusted_keys:                     # Ed25519 public keys allowed to sign plugin files
  - "q0Zq1sZ1Rj9…="
require_signatures: false         # true: refuse every launched plugin without a valid signature

plugins:
  # A program PayMesh launches and supervises.
  - code: acmepay                 # must equal the code in the plugin's manifest
    command: [/opt/paymesh/plugins/acmepay, --log-level=info]
    sha256: 3b4c…e9                # `paymesh plugin hash /opt/paymesh/plugins/acmepay`
    signature: /opt/paymesh/plugins/acmepay.sig   # `paymesh plugin sign`
    manifest_sha256: 91ad…07       # optional: pin the manifest it must send
    user: paymesh-acmepay          # optional: run as this user (PayMesh must run as root)
    egress: proxy                  # default; or direct
    env: {ACMEPAY_REGION: in}      # extra variables (not PAYMESH_* or proxy variables)
    start_timeout: 10s

  # An interpreted plugin: pin the script, not the interpreter.
  - code: demopay
    command: [python3, -I, demopay_plugin.py]   # -I: no PYTHON* variables, no user site-packages
    dir: /opt/paymesh/plugins/demopay
    verify: /opt/paymesh/plugins/demopay/demopay_plugin.py
    sha256: 7f10…aa

  # A sidecar you run yourself, on a Unix socket or over mutual TLS.
  - code: zetapay
    socket: /run/zetapay/plugin.sock
    token_file: /run/secrets/zetapay-token
  - code: omegapay
    address: omegapay-plugin.payments.svc:7443
    token_file: /run/secrets/omegapay-token
    tls: {ca: /etc/paymesh/plugin-ca.pem, cert: /etc/paymesh/plugin-client.pem, key: /etc/paymesh/plugin-client.key, server_name: omegapay-plugin}
    required: false               # PayMesh starts without it when it does not answer
```

- Paths may be relative to the plugins file's directory, but the command's own arguments are read by the
  program from `dir`: give `verify` and script arguments as **absolute paths**, so the file checked is the file
  run.
- `required` (default `true`): PayMesh refuses to start when the plugin fails its checks or does not answer.
  With `false` it starts without it, and that plugin's connections answer as an adapter missing from this build
  until PayMesh restarts.
- The code must not be one of a built-in adapter (`stripe`, `razorpay`, …, `sandbox`).
- Each launched plugin gets its own directory, `<PAYMESH_PLUGIN_DIR>/paymesh-plugins-…/<code>/` (mode 0700,
  owned by the plugin's `user`), holding its socket and serving as its `HOME` and `TMPDIR`; plugins cannot reach
  each other's sockets unless they run as the same user. The default `PAYMESH_PLUGIN_DIR` is the system's
  temporary directory; socket paths are limited to about 100 characters.

Check a plugins file before you deploy it:

```bash
paymesh plugin check --file /etc/paymesh/plugins.yaml
```

It starts every plugin as `paymesh serve` would, prints each one's version, manifest and file hashes and
features, and checks its capabilities against the features it implements. It exits with status 1 on a problem.

## Trust

A plugin you launch runs code on your server. In `production` mode PayMesh refuses a launched plugin that is
neither **pinned** nor **signed**:

- **Pin** the file with its SHA-256 (`paymesh plugin hash <file>`). PayMesh checks it before every launch,
  including restarts, so a file that changed on disk is never run. Update the pin when you upgrade.
- **Sign** it when someone else builds your plugins, or to avoid editing the file at every release:

  ```bash
  paymesh plugin keygen --out plugin-signing.pem      # once; prints the public key for trusted_keys
  paymesh plugin sign --key plugin-signing.pem --out acmepay.sig acmepay
  ```

  The signature covers the file's SHA-256. Keep the private key where plugins are built, not on PayMesh's
  servers. `require_signatures: true` refuses every launched plugin without a valid signature.

PayMesh checks the file by its path and then starts it by that path: whoever can write the file or its
directory can swap it in between. Keep plugin files and their directories writable only by root.

PayMesh trusts a plugin's answers no further than its own connections. Observation sources other than
`sync_response`, `status_inquiry` and `webhook` are cleared, error messages and failure messages are cut to
1000 bytes and provider codes to 100, durations out of range are refused, and manifest `deadlines` longer
than 2 minutes are shortened to 2 minutes. A manifest may declare at most 32 credentials and 64 egress hosts
per environment, and a wildcard host needs at least two labels after `*.` (`*.acme.example`, not `*.com`).
The code `plugin` is reserved.

For an interpreted plugin set `verify` to the script. The interpreter itself is not checked; neither are other
files the script reads or imports, so keep the plugin's directory writable only by root. A manifest the script
reads from a file is pinned only by `manifest_sha256`: set it. Run interpreters in isolated mode (`python3 -I`)
so that environment variables and user packages cannot change what runs.

## Isolation

- **Environment.** A launched plugin gets only `PAYMESH_PLUGIN_SOCKET`, `PAYMESH_PLUGIN_TOKEN`, `HOME` and
  `TMPDIR` (a private directory), `PATH`, `LANG`, `LC_ALL`, `TZ`, the proxy variables and your `env`. None of
  PayMesh's own settings (database URL, master key, pepper) reach it.
- **User.** With `user` (and optionally `group`) PayMesh starts the plugin as that user, which requires PayMesh
  to run as root. Without it the plugin runs as PayMesh's user and could read PayMesh's files (its key file,
  for example): set `user` for any plugin you did not write. In containers, run third-party plugins as
  sidecars in their own container instead.
- **Egress.** With `egress: proxy` the plugin's `HTTPS_PROXY` points at PayMesh's egress proxy, which opens TLS
  connections only to the hosts in the plugin's manifest (`egress_hosts`), on port 443, and refuses everything
  else (`paymesh_plugin_egress_denied_total`), including manifest hosts that resolve to loopback, private or
  link-local addresses such as a cloud metadata service, reserved ranges, and NAT64 or 6to4 addresses that carry
such an IPv4 address. Targets must be plain host names or addresses (no IPv6 zone). A plugin can ignore the variable, so **also block its direct
  traffic** (a firewall rule for its user, or a NetworkPolicy for a sidecar). `egress: direct` sets no proxy:
  then the network alone restricts it.
- **Processes.** When a plugin's process ends, PayMesh kills what is left of its process group. A process that
  leaves the group (`setsid`) escapes this: contain plugins you did not write with their own user or container.
- **Logs.** A launched plugin's standard output and error are logged by PayMesh as `plugin output` lines, with
  card numbers masked. A plugin must never print credentials.

## Writing a plugin

- **In Go**, write an adapter as in [adapter development](adapter-development.md) and serve it:

  ```go
  func main() {
      if err := adapterplugin.Serve(acmepay.New(), acmepay.ManifestYAML); err != nil {
          log.Fatal(err)
      }
  }
  ```

  (`adapterplugin` is `github.com/paymesh/paymesh/adapters/plugin`.) `Serve` listens where PayMesh says, checks
  the token, rebuilds the connection with the call's credentials and an HTTP client limited to the manifest's
  hosts, and exits when PayMesh stops it or dies.
- **In another language**, implement the [plugin protocol](../reference/plugin-protocol.md): an HTTP server on a
  Unix socket, one POST route per method, JSON bodies listed in [plugin wire types](../reference/plugin-wire-types.md).
  [`adapters/plugin/examples/demopay`](../../adapters/plugin/examples/demopay) is a complete plugin in Python
  with the standard library only, with a mock provider and tests to start from.

A plugin's adapter follows every rule of a built-in one: a new adapter is `experimental`, declares only
capabilities it passes tests for, maps every provider status and error, and says `reached_provider: no` only
when the provider certainly did not see the request.

## Operating plugins

- **State.** `GET /v1/admin/adapters` (and the connection form in the dashboard) shows each plugin's `plugin`
  object: `state` (`up`, `down`, `starting`), since when, and its restarts. Its errors stay in PayMesh's logs.
- **Metrics.** `paymesh_plugin_up{plugin}`, `paymesh_plugin_restarts_total{plugin}`,
  `paymesh_plugin_egress_denied_total{plugin}` ([metrics](../reference/metrics.md#providers-and-adapters)), and the
  usual provider metrics with the plugin's code as `provider`.
- **Upgrading a plugin.** Replace the file, update its `sha256` (or signature), and restart PayMesh. A plugin
  that sends a different manifest is not taken back by a running PayMesh: the registry was built from the old
  one. Change the manifest's `version` with each release so the attempts record which one ran.
- **Removing a plugin.** Disable its connections first. A connection whose adapter is no longer available stays
  in the database and fails its calls until the plugin is back.
- **A misbehaving plugin.** Follow the [malicious adapter runbook](../operations/runbooks/malicious-adapter-plugin.md#a-plugin).

## Limits

- PayMesh launches plugins on Linux and macOS. On other systems run them as sidecars over mutual TLS.
- The protocol is JSON over HTTP, not the gRPC the spec names ([ADR 0006](../adr/0006-plugin-protocol-json.md)).
- See also [known limitations](../operations/known-limitations.md).
