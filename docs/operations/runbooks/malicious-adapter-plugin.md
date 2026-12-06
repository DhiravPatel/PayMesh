# Runbook: malicious or compromised adapter plugin

An out-of-process adapter plugin (05 §5.6) or a community adapter behaves maliciously:
exfiltrating credentials, forging observations, or calling unexpected hosts.

## Detection

- Egress violations: connections to hosts not in the manifest's `egress_hosts` (NetworkPolicy
  denies, egress proxy logs).
- Provider webhook signature failures or observations that disagree with status inquiries.
- Plugin binary signature verification failures (Enterprise signed plugins).
- Unexpected `paymesh_adapter_unmapped_code_total` or error class patterns for that provider.

## Severity

SEV-1 (credentials of every connection using the plugin are at risk).

## Immediate containment

1. Disable the plugin and every connection using it:
   `POST /v1/admin/connections/{id}/disable` for each; stop the plugin process/sidecar.
2. Block its egress entirely (NetworkPolicy / firewall).
3. Payments in flight on those connections stay `unknown` and are resolved later by status
   inquiry with a trusted adapter version or by reconciliation.

## Data to preserve

- Plugin binary/image digest, manifest and manifest hash from the handshake.
- Egress logs, plugin logs, core logs for plugin calls.
- Observations produced by the plugin (attempt timelines) for the window.

## Communication

- Affected merchants; the plugin's maintainer; security advisory if a distributed plugin is
  affected (SECURITY.md process).

## Recovery

1. Rotate credentials of all connections that used the plugin, at the provider and in PayMesh
   (`POST /v1/admin/connections/{id}/rotate_credentials`, `overlap_hours: 0`). Credentials are
   passed to plugins per call, so every credential used during the exposure is presumed leaked.
2. Replace the plugin with a trusted, verified version (or the built-in adapter); re-enable
   connections after `POST /v1/admin/connections/{id}/validate`.
3. Re-verify payment state: run status sync on payments decided by the plugin during the window.

## Reconciliation

- Reconcile every affected connection for the exposure window; forged observations show up as
  `status_mismatch` / `missing_at_provider`.

## Post-incident review

- Plugin supply chain (signing, review), egress enforcement, whether the manifest hash check caught
  the change.
