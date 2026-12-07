# Runbook: malicious or compromised adapter

A community or third-party adapter behaves maliciously: exfiltrating credentials, forging
observations, or calling unexpected hosts.

**This release has no out-of-process plugin host** (spec 05 §5.6 is planned, see
[adapter development](../../guides/adapter-development.md#out-of-process-plugins-not-in-this-release)).
Every adapter, including a third-party one built into a custom binary, runs inside the PayMesh
process with the core's privileges. A malicious adapter can therefore read every connection's
decrypted credentials (not only those of its own connections), the key-encryption key or Vault
token, the pepper and the database connection. Treat a confirmed case as a compromise of the
PayMesh process, not of one integration.

## Detection

- Egress violations: connections from PayMesh to hosts not in any adapter manifest's
  `egress_hosts` (NetworkPolicy denies, firewall or egress proxy logs). The SDK HTTP client
  enforces the allowlist only for adapters that use it.
- Provider webhook signature failures or observations that disagree with status inquiries.
- Unexpected `paymesh_adapter_unmapped_code_total` or error class patterns for that provider.
- A binary or image digest that differs from the one you built or reviewed.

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
  and whether the out-of-process plugin host should be prioritised.
