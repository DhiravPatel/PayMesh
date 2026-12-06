# Security policy

PayMesh routes payments and stores provider credentials. We treat security reports as our highest
priority and are grateful for coordinated disclosure.

## Reporting a vulnerability

**Do not open a public issue, discussion or pull request for a security problem.**

Report it privately in one of these ways:

1. **GitHub private vulnerability reporting** (preferred): open
   <https://github.com/paymesh/paymesh/security/advisories/new>.
2. **Email**: send it to **security@paymesh.example**. If the report contains exploit details or credentials, ask
   for our current encryption key first and we will reply with it.

Please include:

- the affected component (core API, worker, adapter `<name>`, dashboard, checkout.js, an SDK, the Helm
  chart, or a container image) and its version or commit;
- the deployment model if relevant (Docker Compose, Helm, systemd);
- steps to reproduce, a proof of concept, and the impact you observed. Examples of impact: cross-tenant access,
  a double charge, a bypassed webhook signature, credential disclosure, SSRF;
- whether the issue is already public or being exploited.

Never test against payments or accounts you do not own. Use the sandbox (`PAYMESH_SANDBOX_ENABLED=true`) and
provider test modes. Never move real money to prove an issue.

## What happens next

| Step | Target |
|---|---|
| Acknowledgement of your report | 2 business days |
| Initial assessment and severity (CVSS v4) | 5 business days |
| Fix or mitigation for critical and high severity | 30 days |
| Coordinated public disclosure | at most **90 days** after the report, or earlier once a fix is released |

We will keep you updated, credit you in the advisory unless you prefer otherwise, and request a CVE through
GitHub Security Advisories. If a vulnerability is being actively exploited, we may disclose sooner, after a
fix or mitigation is available. If we need more than 90 days, we will explain why and agree a new date with
you.

## Supported versions

| Version | Security fixes |
|---|---|
| Latest minor release (`1.x` once released; currently `0.x`) | Yes |
| Previous minor release | Yes, for 6 months after the next minor release |
| Older releases | No. Please upgrade (docs/guides/upgrading.md) |

Fixes are released as patch versions with a GitHub Security Advisory. Container images
(`ghcr.io/paymesh/paymesh`) are rebuilt for base-image vulnerabilities that are fixable.

## Scope

In scope:

- this repository: the core, adapters, migrations, the dashboard, checkout.js and server SDKs;
- the release artifacts: binaries, container images, the Helm chart and the reference proxy configurations.

Out of scope:

- vulnerabilities in payment providers' own APIs (report those to the provider);
- missing hardening in a deployment that ignores the documented configuration, for example `/metrics`
  exposed publicly or `PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS=true` in production;
- denial of service that needs volumetric traffic;
- reports produced only by automated scanners, without a demonstrated impact.

## Verifying releases

Release checksums, container images and SBOMs are signed with Sigstore cosign (keyless, GitHub OIDC). SLSA
provenance is attached to each release. See the release notes for verification commands.

## Operators

If you run PayMesh and suspect a compromise, follow the runbooks in
[docs/operations/runbooks/](docs/operations/runbooks/). Examples:
[API key leak](docs/operations/runbooks/api-key-leak.md),
[provider credential compromise](docs/operations/runbooks/provider-credential-compromise.md) and
[cross-tenant exposure](docs/operations/runbooks/cross-tenant-exposure.md). The threat model is in
[docs/security/threat-model.md](docs/security/threat-model.md).
