# Regulatory and legal boundary

> **This is not legal advice.** Everything on this page is a design assumption or an open
> question marked **[Legal review]** in the PayMesh specification. Each item MUST be reviewed by
> qualified counsel for every jurisdiction where PayMesh is offered or self-hosted by a merchant
> before it is relied on. Regulations change; verify current texts.

Sources: spec 01 §1.10, assumptions A-4 to A-7 (00 §3), 01 §1.9, 03 §3.12, 09 §9.2 and §9.7,
10 §10.2.4-10.2.5, 15 §15.8.

## Design position: technology service provider

PayMesh is designed as a technology service provider (TSP), not a payment gateway, payment
aggregator, acquirer, bank or UPI participant:

1. Each merchant contracts directly with each payment provider and passes that provider's
   onboarding and KYC (assumption A-5).
2. Funds flow from customer to provider to the merchant's settlement account, never through
   PayMesh.
3. PayMesh holds no stored-value balance and never pools funds.
4. PayMesh does not decide whether a merchant may accept payments; providers do.

Self-hosted Community and Enterprise: PayMesh (the project/company) is a software publisher (and
support vendor for Enterprise); the merchant operates the software. PayMesh Cloud: PayMesh is a
technology service provider and data processor for merchants.

## Items counsel must review before SaaS launch (01 §1.10)

| Area | Question |
|---|---|
| RBI payment aggregator framework | Confirm that a non-fund-handling orchestration layer does not require PA authorisation. RBI's PA rules have been revised (directions issued in 2025 consolidating PA rules) and the current text must be used. [Unverified on exact title and date] |
| RBI storage of payment system data (2018) | Whether PayMesh Cloud's India region satisfies data localisation for the payment data it stores; whether any data may be processed abroad. |
| RBI card tokenization / CoF rules | PayMesh and merchants MUST NOT store actual card data; only provider or network tokens. |
| RBI e-mandate rules for recurring payments | AFA exemptions and limits for recurring debits apply to mandates created through providers. Limits change; read from configuration, never hard-code. |
| NPCI UPI rules | UPI flows are offered only through providers that are UPI-authorised. Collect-request rules have changed (P2P collect ended 1 Oct 2025). |
| India DPDP Act 2023 and rules | PayMesh Cloud acts as a data processor for merchants; data processing agreements, breach notification, retention. |
| GDPR / UK GDPR | EU/UK region; processor obligations, standard contractual clauses. |
| PCI DSS v4.0.1 | Community avoids cardholder-data scope; SaaS still needs a PCI DSS assessment if it can affect the security of card flows (for example by serving checkout scripts). |
| Sanctions and export | Restrictions on serving certain jurisdictions in SaaS. |
| Provider terms | Some providers restrict third-party platforms from holding merchant credentials or from routing; each provider's terms MUST be reviewed. |

## Related [Legal review] items elsewhere in the specification

### Assumptions (00 §3)

| ID | Assumption | Review question |
|---|---|---|
| A-4 | Open-source core (Apache-2.0, proposed) + commercial Enterprise Edition | Licence choice, contributor terms (DCO or CLA), separation of `ee/` code (REQ-ED-001), trademark. Must be confirmed in Phase 0. |
| A-5 | Merchants contract directly with every provider and own their credentials; PayMesh never holds funds | Keeps PayMesh a TSP rather than a payment aggregator. Requires legal confirmation per jurisdiction. |
| A-6 | Hosted SaaS launches first in India (data stored in India), later EU and US | Data localisation rules for payment data in India (RBI 2018 storage directive). |
| A-7 | Card data never touches PayMesh in Community; a PCI DSS scoped card vault is Enterprise/SaaS-only and later | Confirms Community stays out of cardholder-data scope as far as possible. |

### Pricing and fund flows (01 §1.9)

- **REQ-BIZ-001** SaaS pricing MUST NOT be a percentage of payment value. Percentage pricing makes
  PayMesh look like a payment intermediary and conflicts with A-5. **[Legal review]**
- **REQ-BIZ-002** PayMesh MUST NOT collect provider fees, net settlements, or receive any part of
  payment proceeds.
- **REQ-BIZ-003** Marketing MUST state that provider processing fees (MDR and others) still apply
  and are paid by the merchant directly to each provider.

### Card data and PCI DSS (09 §9.2)

- Community Edition is designed so that PayMesh never receives cardholder data (PAN, CVV, PIN,
  track data). Any request field that looks like a PAN is rejected (REQ-PCI-001).
- checkout.js loads provider card components in provider-controlled iframes, but checkout.js is
  itself a script on the payment page: PCI DSS v4.0.1 requirements 6.4.3 (payment page scripts)
  and 11.6.1 (change detection) apply to the merchant page and, for hosted checkout, to PayMesh
  Cloud. **[Legal review / QSA review]**
- In India, RBI rules prohibit merchants and their technology providers from storing actual card
  data (CoF tokenization framework); only tokens issued by authorised token requestors may be
  stored. PayMesh stores only provider/network token references. **[Legal review]**
- A future card vault is a separate service with its own PCI DSS assessment (REQ-PCI-003).

### Compliance programme for PayMesh Cloud (09 §9.7)

| Item | Target | Status |
|---|---|---|
| SOC 2 Type II | Within 12 months of Cloud GA | Planned |
| ISO/IEC 27001 | Within 18 months | Planned |
| PCI DSS | SAQ/ROC scope determined with a QSA before Cloud GA (hosted checkout scripts) | Planned **[QSA review]** |
| RBI data localisation | India region; payment data stored only in India | **[Legal review]** |
| DPDP Act (India) | Processor agreements, breach notification process | **[Legal review]** |
| GDPR | EU region, DPA, SCCs | Later |

### UPI collect and AutoPay (10 §10.2.4, §10.2.5)

- NPCI discontinued P2P collect requests from 1 October 2025 (verified via news reports of the
  NPCI circular). Merchant (P2M) collect has been subject to separate restrictions and may be
  limited by providers **[Unverified current P2M status]**. PayMesh offers `collect` only when the
  routed connection declares it and the tenant enables it (default off).
- UPI AutoPay executions above the authentication-free limit require customer authentication under
  RBI e-mandate rules; limits have changed over time (for example a general limit with higher
  limits for specific categories) and MUST be configured per connection, never hard-coded.
  **[Legal review]**
- Pre-debit notification requirements for recurring card and UPI AutoPay debits are handled by the
  provider for provider-managed mandates; PayMesh records provider-reported notification status
  and enforces the provider-required lead time. **[Legal review]** (also 03 §3.12)

### Data retention (15 §15.8)

Default retention values, in particular **10 years for payments, attempts, refunds and disputes**
and **7 years for audit events**, are placeholders. Accounting, tax, anti-money-laundering and
dispute obligations vary by jurisdiction and merchant type. **[Legal review]** They are
configurable; operators must set them according to their own counsel's advice. Customer PII is kept
while the customer is active plus 3 years or until a deletion request, which anonymises PII while
keeping amounts and references required for accounting and disputes (09 §9.6).

## What PayMesh does not claim

PayMesh does not claim regulatory approvals it does not hold, does not claim to remove provider
fees, and does not act as a UPI PSP, TPAP, payment aggregator or payment gateway (01 §1.8.1,
§1.12).

## Process

1. Phase 0 (legal review): confirm A-1 to A-10, licence choice, TSP legal opinion for India.
2. Before PayMesh Cloud launch in any region: complete the table above for that region.
3. On every regulatory change (RBI, NPCI, DPDP rules, PCI DSS versions): re-review the affected
   rows; the payment method catalogue and limits are data and must be reviewed every release.
4. Record counsel's conclusions (not in this repository if privileged) and update the status of
   each item here as "reviewed on <date>, see <reference>".
