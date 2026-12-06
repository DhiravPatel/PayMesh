#!/usr/bin/env python3
"""
Appendix A generator: PayMesh state-aware failover and outcome decision table.

Every row is one combination of
    operation x method/flow x fault x provider idempotency strength x status-by-reference
    support x alternate eligible connection x customer context x webhook that arrives later
and the expected outcome is COMPUTED by `decide()` below, which implements the normative
procedure in 06-routing-and-failover.md section 6.9.3 and the state machines in
03-domain-and-state-machines.md. Reviewers should audit this file, not the rows.

Assumptions fixed for every row (stated in the appendix header):
  - Tenant routing policy = example policy in 06 section 6.3 (default failover on_codes).
  - Attempt budget and time-to-expiry are not exhausted.
  - parallel_on_unknown = off, auto_refund_duplicates = off (defaults).
  - Webhook column describes a verified provider webhook that arrives after the fault.

Usage: python3 -I appendix-A-generator.py <output_dir>
"""
import itertools
import os
import sys

OPERATIONS = [
    ("create_payment", "CRT"),
    ("mandate_create", "MDC"),
    ("mandate_execute", "MDX"),
    ("capture", "CAP"),
    ("void", "VOD"),
    ("cancel_pending", "CNP"),
    ("refund_create", "RFD"),
    ("status_sync", "SYN"),
]

METHODS = [
    "upi_intent", "upi_qr", "upi_collect", "upi_autopay",
    "card_hosted", "card_sdk", "card_saved_nonportable", "card_saved_portable",
    "netbanking", "wallet_redirect", "emi_card", "bnpl_redirect",
    "bank_transfer_va", "intl_apm_redirect",
]

FAULTS = [
    "none_success", "decline_hard", "insufficient_funds", "customer_abandoned",
    "authentication_required", "risk_rejected_by_provider",
    "connect_refused", "dns_failure", "tls_handshake_failure",
    "timeout_after_write", "reset_after_write", "http_5xx_ambiguous", "unparseable_2xx",
    "adapter_crash", "http_5xx_definitive", "http_429", "bank_unavailable",
    "amount_limit_exceeded", "provider_config_error", "credentials_invalid",
    "not_found_after_visibility", "pending_long", "late_success_after_failure",
    "webhook_out_of_order", "duplicate_capture_at_provider",
]

IDEMPOTENCY = ["none", "weak", "strong"]
STATUS_BY_REF = ["yes", "no"]
ALTERNATE = ["yes", "no"]
CUSTOMER_CTX = ["s2s_or_policy_off", "interactive_policy_on"]
WEBHOOK = ["none", "success", "failure"]

CARD = {"card_hosted", "card_sdk", "card_saved_nonportable", "card_saved_portable", "emi_card"}
UPI = {"upi_intent", "upi_qr", "upi_collect", "upi_autopay"}
MANDATE_METHODS = {"upi_autopay", "card_hosted", "card_sdk", "card_saved_nonportable",
                   "card_saved_portable", "netbanking"}
NO_FAILOVER_OPS = {"capture", "void", "refund_create", "mandate_execute", "cancel_pending"}

SUCCESS_EVENTS = {
    "create_payment": "payment.requires_action, payment.succeeded",
    "mandate_create": "mandate.requires_action, mandate.active",
    "mandate_execute": "payment.succeeded",
    "capture": "payment.succeeded",
    "void": "payment.cancelled",
    "cancel_pending": "payment.cancelled",
    "refund_create": "refund.processing, refund.succeeded",
}
FAILURE_EVENTS = {
    "create_payment": "payment.failed",
    "mandate_create": "mandate.failed",
    "mandate_execute": "payment.failed",
    "capture": "payment.capture_failed",
    "void": "none (void failed; payment stays authorized)",
    "cancel_pending": "none (cancel rejected; late success still accepted)",
    "refund_create": "refund.failed",
}
UNKNOWN_STATES = {
    "create_payment": "payment processing, outcome_uncertain=true",
    "mandate_create": "mandate pending_confirmation (uncertain)",
    "mandate_execute": "payment processing, outcome_uncertain=true",
    "capture": "payment authorized; capture operation unknown",
    "void": "payment authorized; void operation unknown",
    "cancel_pending": "payment unchanged; cancel operation unknown",
    "refund_create": "refund unknown (reservation held)",
}
# Faults where the provider provably did not process the request.
NOT_PROCESSED_FAULTS = {"connect_refused", "dns_failure", "tls_handshake_failure",
                        "http_5xx_definitive", "http_429"}

DEFAULT_ON_CODES = {"provider_unavailable", "provider_rate_limited", "upi_bank_unavailable",
                    "netbanking_bank_unavailable", "amount_limit_exceeded",
                    "not_found_at_provider", "provider_configuration_error"}

MAYBE_FAULTS = {"timeout_after_write", "reset_after_write", "http_5xx_ambiguous",
                "unparseable_2xx", "adapter_crash"}
NO_REACH_FAULTS = {"connect_refused", "dns_failure", "tls_handshake_failure"}


def applicable(op, method):
    if op in ("capture", "void"):
        return method in CARD
    if op in ("mandate_create", "mandate_execute"):
        return method in MANDATE_METHODS
    if op == "create_payment":
        return method != "upi_autopay"  # AutoPay is set up through mandate_create
    return True


def decline_code(method, fault):
    if fault == "insufficient_funds":
        return "wallet_insufficient_balance" if method == "wallet_redirect" else "insufficient_funds"
    if fault == "customer_abandoned":
        return "upi_timeout_customer" if method in UPI else "expired"
    if fault == "risk_rejected_by_provider":
        return "risk_rejected_by_provider"
    if method in UPI:
        return "upi_customer_declined"
    if method in CARD:
        return "card_declined"
    return "processing_error"


def bank_code(method):
    if method in UPI:
        return "upi_bank_unavailable"
    if method == "netbanking":
        return "netbanking_bank_unavailable"
    return "provider_unavailable"


def object_states(op):
    """Return (object name, success state, failure state) for the operation."""
    return {
        "create_payment": ("payment", "requires_customer_action->succeeded", "failed"),
        "mandate_create": ("mandate", "requires_customer_action->active", "failed"),
        "mandate_execute": ("payment", "succeeded", "failed"),
        "capture": ("payment", "succeeded", "authorized (capture_failed event)"),
        "void": ("payment", "cancelled", "authorized (void failed)"),
        "cancel_pending": ("payment", "cancelled", "unchanged; listen for late success"),
        "refund_create": ("refund", "processing->succeeded", "failed (reservation released)"),
        "status_sync": ("payment", "per provider status", "unchanged"),
    }[op]


def resolve_unknown(idem, sbr, webhook, op):
    """How an unknown outcome is resolved. Returns (resolution text, final note)."""
    if webhook == "success":
        return "webhook resolves", "success"
    if webhook == "failure":
        return "webhook resolves", "failure"
    if sbr == "yes":
        return "status inquiry by reference (06 s6.9.4 schedule)", "per inquiry"
    if idem == "strong":
        return "idempotent replay with same key (no status-by-ref)", "per replay"
    return "stays unknown; reconciliation, then manual review at 7d", "pending recon"


def decide(op, method, fault, idem, sbr, alt, ctx, webhook):
    """Compute expected outcome. Returns dict of column values."""
    obj, ok_state, fail_state = object_states(op)
    r = {"attempt": "", "object": "", "resend": "0", "failover": "no", "event": "", "rule": ""}

    if not applicable(op, method):
        r.update(attempt="none", object="unchanged", event="none (HTTP 422 capability_not_supported)",
                 rule="06 s6.4 r3/r7; 04 s4.12")
        return r

    # ---- status_sync is a read; faults affect the inquiry call itself ----
    if op == "status_sync":
        if fault in MAYBE_FAULTS | NO_REACH_FAULTS | {"http_5xx_definitive", "http_429",
                                                     "credentials_invalid", "provider_config_error"}:
            extra = "; alert credentials" if fault in ("credentials_invalid", "provider_config_error") else ""
            r.update(attempt="unchanged", object="unchanged",
                     event="none; inquiry rescheduled with backoff" + extra, rule="06 s6.9.4")
        elif fault == "not_found_after_visibility":
            if sbr == "yes":
                fo = "yes" if (alt == "yes" and method != "card_saved_nonportable") else "no"
                r.update(attempt="failed(not_found_at_provider) after 2 checks >=30s apart",
                         object="processing (new attempt)" if fo == "yes" else "failed",
                         failover=fo, event="payment.attempt_failed" if fo == "yes" else "payment.failed",
                         rule="03 A7; 06 s6.9.3 s4-s7")
            else:
                r.update(attempt="unknown (lookup by provider id only)", object="processing, outcome_uncertain",
                         event="none", rule="05 StatusCaps; 06 s6.9.4")
        elif fault == "pending_long":
            r.update(attempt="processing", object="processing", event="none; expiry rules 03 s3.10",
                     rule="03 s3.10")
        elif fault == "webhook_out_of_order":
            r.update(attempt="succeeded (stale observation ignored)", object="succeeded",
                     event="payment.succeeded once", rule="03 s3.7 partial order")
        elif fault == "late_success_after_failure":
            r.update(attempt="failed->succeeded", object="failed->succeeded (late_success)",
                     event="payment.succeeded late_success=true", rule="03 P23")
        elif fault == "duplicate_capture_at_provider":
            r.update(attempt="succeeded + second provider txn", object="succeeded",
                     event="payment.duplicate_detected; recon duplicate", rule="03 REQ-SM-003; 08 s8.7")
        else:
            r.update(attempt="per provider status", object="per provider status",
                     event="event for any state change", rule="03 s3.6/s3.7")
        return r

    # ---- side-effecting operations ----
    def apply_late(base_event):
        if webhook == "success":
            if op == "create_payment" and r["failover"] == "yes":
                return base_event + "; late success on attempt 1 -> if attempt 2 also succeeds: payment.duplicate_detected"
            return base_event + "; then late success (verified) -> succeeded, late_success=true"
        if webhook == "failure":
            return base_event + "; failure webhook confirms, no change"
        return base_event

    if fault == "none_success" or fault == "webhook_out_of_order":
        note = "" if fault == "none_success" else "; stale webhook ignored"
        wh = ""
        if webhook == "failure":
            wh = "; later failure webhook is backward, recorded and ignored"
        elif webhook == "success":
            wh = "; success webhook deduplicated"
        r.update(attempt="succeeded" if op not in ("cancel_pending", "void") else "cancelled",
                 object=ok_state, event=f"{SUCCESS_EVENTS[op]}{note}{wh}",
                 rule="03 s3.6 / s3.11")
        return r

    if fault == "duplicate_capture_at_provider":
        r.update(attempt="succeeded", object=ok_state,
                 event="recon detects duplicate provider txn -> alert; refund manual (auto off)",
                 rule="08 s8.7 duplicate")
        return r

    if fault == "pending_long":
        res, _ = resolve_unknown(idem, sbr, webhook, op)
        r.update(attempt="processing", object=f"{obj} processing",
                 event=f"wait; {res}; never failed while provider says pending", rule="10 s10.2.7; 06 WAIT")
        return r

    if fault == "authentication_required":
        if method in CARD and op in ("create_payment", "mandate_create", "mandate_execute"):
            r.update(attempt="requires_action (3DS on same provider)", object="requires_customer_action",
                     event="payment.requires_action", rule="04 s4.12 authentication_required; 10 s10.3")
            return r
        code, eligible, reached_customer = "unknown", False, False
    elif fault in ("decline_hard", "insufficient_funds", "customer_abandoned", "risk_rejected_by_provider"):
        code, eligible = decline_code(method, fault), False
        reached_customer = fault != "risk_rejected_by_provider"
    elif fault in NO_REACH_FAULTS:
        code, eligible, reached_customer = "provider_unavailable", True, False
    elif fault == "http_5xx_definitive":
        code, eligible, reached_customer = "provider_unavailable", True, False
    elif fault == "http_429":
        code, eligible, reached_customer = "provider_rate_limited", True, False
    elif fault == "bank_unavailable":
        code = bank_code(method)
        eligible, reached_customer = True, method in UPI or method == "netbanking"
    elif fault == "amount_limit_exceeded":
        code, eligible, reached_customer = "amount_limit_exceeded", True, False
    elif fault in ("provider_config_error", "credentials_invalid"):
        code, eligible, reached_customer = "provider_configuration_error", True, False
    elif fault == "not_found_after_visibility":
        # create was lost; subsequent inquiry says not found
        if sbr == "yes":
            code, eligible, reached_customer = "not_found_at_provider", True, False
        else:
            res, _ = resolve_unknown(idem, sbr, webhook, op)
            r.update(attempt="unknown", object=UNKNOWN_STATES[op],
                     resend="up to 2 (same key)" if idem == "strong" else "0",
                     event=f"not-found cannot be observed without status-by-ref; {res}",
                     rule="05 StatusCaps; 06 s6.9.3 s2")
            return r
    elif fault == "late_success_after_failure":
        code, eligible, reached_customer = decline_code(method, "decline_hard"), False, True
    elif fault in MAYBE_FAULTS:
        res, final = resolve_unknown(idem, sbr, webhook, op)
        resend = "up to 2 (same op, same provider key)" if idem == "strong" else "0"
        if idem == "strong":
            res = "same-op retry first; if still unknown: " + res
        if final == "success":
            obj_state = ok_state
        elif final == "failure":
            obj_state = fail_state + " (provider-reported code; failover only if code eligible)"
        else:
            obj_state = UNKNOWN_STATES[op]
        first_ev = "payment.processing(outcome_uncertain)" if obj == "payment" and op in (
            "create_payment", "mandate_execute") else "no event until resolved"
        r.update(attempt="unknown", object=obj_state, resend=resend,
                 failover="no (blocked while unknown)" if op not in NO_FAILOVER_OPS else "no (operation never fails over)",
                 event=f"{first_ev}; {res}",
                 rule="05 s5.3.2 Reach=Maybe; 06 s6.9.3 s2-s3; 03 REQ-SM-001")
        if fault == "adapter_crash":
            r["event"] += "; plugin restart then resolution"
        return r
    else:
        raise ValueError(fault)

    # Definitive failure path
    attempt_state = f"failed({code})"
    if fault in ("provider_config_error", "credentials_invalid"):
        attempt_state += "; alert connection.credentials_invalid"
    if fault == "late_success_after_failure":
        attempt_state += " then succeeded (late)"

    if op in NO_FAILOVER_OPS:
        if fault in NOT_PROCESSED_FAULTS:
            r.update(attempt=f"operation failed({code}), not processed", resend="up to 3 over 10 min (worker, same connection)",
                     object=f"unchanged until retries exhausted, then {fail_state}",
                     event=apply_late(f"no event while retrying; then {FAILURE_EVENTS[op]}"),
                     rule="06 s6.9.3 s1; 08 REQ-RFD-010")
            return r
        ev = FAILURE_EVENTS[op] + f" ({code})"
        if fault == "late_success_after_failure":
            ev = f"{FAILURE_EVENTS[op]} -> late success applied (verified)"
        r.update(attempt=attempt_state, object=fail_state,
                 event=apply_late(ev), rule="06 s6.9.3 s1 (operation never fails over)")
        return r

    if fault == "late_success_after_failure":
        r.update(attempt=attempt_state, object="failed -> succeeded (late_success=true)",
                 event="payment.failed then payment.succeeded late_success", rule="03 P23")
        return r

    if not eligible:
        r.update(attempt=attempt_state, object=fail_state,
                 event=apply_late(f"{FAILURE_EVENTS[op]} ({code})"),
                 rule="06 s6.9.3 s4 (code not in on_codes)")
        return r

    if reached_customer and ctx == "s2s_or_policy_off":
        r.update(attempt=attempt_state, object=fail_state,
                 event=apply_late(f"{FAILURE_EVENTS[op]} ({code}); merchant must re-initiate"),
                 rule="06 s6.9.3 s5")
        return r

    if method == "card_saved_nonportable":
        r.update(attempt=attempt_state, object=fail_state,
                 event=apply_late(f"{FAILURE_EVENTS[op]} ({code}); token_not_portable excludes alternates"),
                 rule="06 s6.4 r8")
        return r

    if alt == "no":
        r.update(attempt=attempt_state, object=fail_state,
                 event=apply_late(f"{FAILURE_EVENTS[op]} ({code}); no alternate eligible"),
                 rule="06 s6.9.3 s7")
        return r

    r["failover"] = "yes"
    shown = "new next_action shown in checkout" if reached_customer else "transparent to customer"
    r.update(attempt=attempt_state, object=f"{obj} processing (attempt 2 on alternate; {shown})",
             event=apply_late(f"{'payment.attempt_failed' if obj == 'payment' else 'mandate setup retried'} ({code}); attempt 2 created"),
             rule="06 s6.9.3 s4-s7 FAILOVER_TO")
    return r


HEADER_TEMPLATE = """# Appendix A.{idx} — Decision table: `{op}`

Generated by `appendix-A-generator.py`. Do not edit by hand. Each row's expected outcome is computed
from the failover procedure (06 §6.9.3) and the state machines (03). Fixed assumptions: example
routing policy of 06 §6.3 with default failover codes; attempt budget and time not exhausted;
`parallel_on_unknown` off; `auto_refund_duplicates` off; the Webhook column is a verified provider
webhook arriving after the fault.

Columns: **Idem** = provider idempotency strength for this operation; **SBR** = status inquiry by
our reference supported; **Alt** = another eligible healthy connection exists; **Ctx** = customer
context (`s2s_or_policy_off` or `interactive_policy_on` meaning a PayMesh checkout session is open and
`failover.after_customer_action` is enabled); **Resend** = same-operation resends to the same provider.

Rows in this file: {rows}

| ID | Method | Fault | Idem | SBR | Alt | Ctx | Webhook | Attempt | Object state | Resend | Failover | Events / notes | Rule |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
"""


def main():
    out = sys.argv[1] if len(sys.argv) > 1 else "."
    total = 0
    index_rows = []
    for idx, (op, abbr) in enumerate(OPERATIONS, start=1):
        combos = list(itertools.product(METHODS, FAULTS, IDEMPOTENCY, STATUS_BY_REF,
                                        ALTERNATE, CUSTOMER_CTX, WEBHOOK))
        fname = f"appendix-A{idx:02d}-{op.replace('_', '-')}.md"
        with open(os.path.join(out, fname), "w", encoding="utf-8") as f:
            f.write(HEADER_TEMPLATE.format(idx=idx, op=op, rows=len(combos)))
            for n, (m, flt, idem, sbr, alt, ctx, wh) in enumerate(combos, start=1):
                r = decide(op, m, flt, idem, sbr, alt, ctx, wh)
                f.write(f"| DT-{abbr}-{n:06d} | {m} | {flt} | {idem} | {sbr} | {alt} | {ctx} | {wh} | "
                        f"{r['attempt']} | {r['object']} | {r['resend']} | {r['failover']} | "
                        f"{r['event']} | {r['rule']} |\n")
        total += len(combos)
        index_rows.append((idx, op, fname, len(combos)))
    with open(os.path.join(out, "appendix-A-decision-table.md"), "w", encoding="utf-8") as f:
        f.write("# Appendix A — State-aware failover and outcome decision table (index)\n\n")
        f.write("This appendix is **generated data**, not prose. It enumerates every combination of the "
                "dimensions below and records the outcome computed by `appendix-A-generator.py`, which "
                "implements 06 §6.9.3 and the state machines in 03. Its purposes: (1) a test oracle "
                "(TST-RTE-008 runs the real engine over every row and compares), (2) a review aid for "
                "edge cases. Audit the generator, not the rows.\n\n")
        f.write("Dimensions: operations (%d) × methods (%d) × faults (%d) × idempotency (%d) × "
                "status-by-reference (%d) × alternate connection (%d) × customer context (%d) × "
                "later webhook (%d).\n\n" % (len(OPERATIONS), len(METHODS), len(FAULTS),
                                              len(IDEMPOTENCY), len(STATUS_BY_REF), len(ALTERNATE),
                                              len(CUSTOMER_CTX), len(WEBHOOK)))
        f.write("Rows where the operation does not apply to the method record the defined API "
                "behaviour (422 `capability_not_supported`, no provider call); they are kept so the "
                "oracle also proves that nothing is sent to a provider in those cases.\n\n")
        f.write("| Part | Operation | File | Rows |\n|---|---|---|---|\n")
        for idx, op, fname, n in index_rows:
            f.write(f"| A.{idx} | `{op}` | [{fname}]({fname}) | {n:,} |\n")
        f.write(f"| | **Total** | | **{total:,}** |\n")
    print(total)


if __name__ == "__main__":
    main()
