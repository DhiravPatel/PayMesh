# Runbook: malicious or compromised adapter

A community or third-party adapter behaves maliciously: exfiltrating credentials, forging
observations, or calling unexpected hosts.

First find out where the adapter runs:

- **An out-of-process [plugin](../../guides/plugins.md)** (listed in `PAYMESH_PLUGINS_FILE`). It ran in its
  own process, without PayMesh's environment, and received only the credentials of the connections that use
  it, one call at a time. Assume those credentials leaked, and whatever reached the plugin in requests
  (customer names, e-mail addresses, phone numbers, payment references). The key-encryption key, the pepper,
  the database and other connections' credentials were out of its reach, unless it also ran as PayMesh's
  operating system user (no `user` in the plugins file) and could read PayMesh's files: then treat it as
  compiled in. Follow [the plugin section](#a-plugin) below.
- **Compiled into the `paymesh` binary** (registered in `adapters/all`). It ran inside the PayMesh process
  with the core's privileges and could read every connection's decrypted credentials (not only those of its
  own connections), the key-encryption key or Vault token, the pepper and the database connection. Treat a
  confirmed case as a compromise of the PayMesh process, not of one integration. Follow the rest of this
  runbook.

## A plugin

1. Disable every connection that uses the plugin's adapter (`POST /v1/admin/connections/{id}/disable`).
2. Remove the plugin from the plugins file (or set `required: false` and replace its file with nothing
   runnable) and restart PayMesh on every replica: a plugin PayMesh launched stops with it. Stop a sidecar
   yourself.
3. Keep the plugin file, its signature, its manifest SHA-256 (`paymesh plugin check` or the
   `plugin started` log line) and its output in PayMesh's logs (`plugin output`).
4. Look at `paymesh_plugin_egress_denied_total` and the `plugin egress refused` log lines: the hosts it tried
   to reach outside its manifest. Check the network's own logs too if the plugin could bypass the proxy.
5. Rotate the credentials of the connections that used it, at the provider and in PayMesh
   (`POST /v1/admin/connections/{id}/rotate_credentials`, `overlap_hours: 0`), and change their webhook secrets.
6. If the plugin was signed, remove its key from `trusted_keys` until you know how a bad file got signed.
7. Payments in flight on those connections stay `unknown` and are resolved by status inquiry once a trusted
   version runs again, or by reconciliation.

## Detection

- Egress violations: connections from PayMesh to hosts not in any adapter manifest's
  `egress_hosts` (NetworkPolicy denies, firewall or egress proxy logs). The SDK HTTP client
  enforces the allowlist only for adapters that use it.
- Provider webhook signature failures or observations that disagree with status inquiries.
- Unexpected `paymesh_adapter_unmapped_code_total` or error class patterns for that provider.
- A binary or image digest that differs from the one you built or reviewed; for a plugin, a refused launch
  ("not the pinned", "not by a trusted key") or a plugin that "now sends another manifest".
- `paymesh_plugin_egress_denied_total` rising.

## Severity

SEV-1: the credentials of every connection, and the keys that protect them, are at risk.

## Immediate containment

1. Disable every connection that uses the adapter (`POST /v1/admin/connections/{id}/disable`).
2. Redeploy a binary without the adapter (or the last reviewed version of it); stop every
   process running the suspect build.
3. Block PayMesh egress to everything except the providers you use and merchant webhook
   endpoints (NetworkPolicy, firewall).
4. Payments in flight on those connections stay `unknown` and are resolved later by status
   inquiry with a trusted adapter version or by reconciliation.

## Data to preserve

- The suspect binary or image (digest), its source commit and the adapter manifest.
- Egress logs, PayMesh logs for the window, and the audit log (`paymesh audit verify`).
- Observations produced by the adapter (attempt timelines) for the window.

## Communication

- Affected merchants; the adapter's maintainer; a security advisory if a distributed adapter is
  affected (SECURITY.md process).

## Recovery

Assume everything the process could read has leaked:

1. Change the key-encryption key (configure the new master key or Transit key, then
   `paymesh keys rewrap --old-master-key-file <previous key>`), rotate DEKs
   (`paymesh keys rotate-dek --all`) and lookup keys (`paymesh keys reindex-lookups --all --rotate`).
2. Rotate the credentials of **every** connection, at the provider and in PayMesh
   (`POST /v1/admin/connections/{id}/rotate_credentials`, `overlap_hours: 0`).
3. Change the database password, `PAYMESH_METRICS_TOKEN`, the Vault token and the secret pepper
   ([rotating the secret pepper](../pepper-rotation.md), "When the pepper leaked": every API key
   is rolled and every dashboard password changed).
4. Re-enable connections after `POST /v1/admin/connections/{id}/validate`.
5. Re-verify payment state: run status sync (`POST /v1/payments/{id}/sync`) on payments decided
   through the adapter during the window.

## Reconciliation

- Reconcile every affected connection for the exposure window; forged observations show up as
  `status_mismatch` / `missing_at_provider`.

## Post-incident review

- Adapter supply chain (review, pinning, who can change the build), network egress enforcement,
  and whether the adapter should move out of the binary into a [plugin](../../guides/plugins.md) run as its own user.
