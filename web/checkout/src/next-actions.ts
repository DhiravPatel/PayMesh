/**
 * Renderers for every next_action type (spec 03 §3.8, REQ-NA-002). Each renderer builds DOM
 * nodes (text via textContent only), registers disposers for timers, and never trusts URLs from
 * the API without scheme validation.
 */

import { clear, h, uid } from "./dom";
import type { Translate } from "./i18n";
import { nav } from "./nav";
import { runHandoff } from "./provider-sdk";
import { encodeQr, qrToSvg } from "./qr";
import type { NextAction } from "./types";
import {
  actionFields,
  countdown,
  formatDuration,
  HTTP_SCHEMES,
  safeUrl,
  str,
  UPI_SCHEMES,
  type Platform,
} from "./util";

export interface ActionContext {
  t: Translate;
  platform: Platform;
  /** Announce through the polite live region. */
  announce(message: string): void;
  /** Ask the controller to poll PayMesh now (e.g. after a provider SDK callback). */
  pollNow(): void;
  /** Register cleanup to run when the view changes. */
  onDispose(fn: () => void): void;
  /** Submit an OTP (await_otp). */
  submitOtp(otp: string): Promise<void>;
  /** Request OTP resend (await_otp). */
  resendOtp(): Promise<void>;
  /** PayMesh base URL, in test mode only: links UPI payments of the sandbox to its simulator. */
  simulatorBase?: string;
  /** False when the browser already left for this redirect: Back must not send the customer away again. */
  auto?: boolean;
  /** Back to the list of methods, when there is another one. */
  another?: () => void;
}

export const NEXT_ACTION_TYPES = [
  "upi_intent",
  "upi_qr",
  "upi_collect_pending",
  "redirect",
  "sdk_handoff",
  "display_bank_transfer",
  "await_otp",
] as const;

export function renderNextAction(na: NextAction, ctx: ActionContext): HTMLElement {
  const f = actionFields(na);
  const section = h("section", { class: "pm-action", "data-action": na.type });
  switch (na.type) {
    case "upi_intent":
      upiIntent(section, f, ctx);
      break;
    case "upi_qr":
      upiQr(section, f, ctx);
      break;
    case "upi_collect_pending":
      upiCollect(section, f, ctx);
      break;
    case "redirect":
      redirect(section, f, ctx);
      break;
    case "sdk_handoff":
      sdkHandoff(section, f, ctx);
      break;
    case "display_bank_transfer":
      bankTransfer(section, f, ctx);
      break;
    case "await_otp":
      awaitOtp(section, f, ctx);
      break;
    default:
      // Unknown types (added in a later API version): keep polling, show a neutral message.
      section.appendChild(h("p", { class: "pm-help" }, ctx.t("unknownAction")));
  }
  return section;
}

function timer(ctx: ActionContext, expiresAt: string | undefined, onExpire?: () => void): HTMLElement | null {
  if (!expiresAt || !Number.isFinite(Date.parse(expiresAt))) return null;
  // role=timer is not announced on every tick; expiry is announced once via the live region.
  const el = h("p", { class: "pm-timer", role: "timer", "aria-live": "off" });
  ctx.onDispose(
    countdown(
      expiresAt,
      (ms) => (el.textContent = ms > 0 ? ctx.t("expiresIn", { time: formatDuration(ms) }) : ctx.t("expired")),
      () => {
        ctx.announce(ctx.t("expired"));
        onExpire?.();
        ctx.pollNow();
      },
    ),
  );
  return el;
}

/**
 * Test mode: no real UPI app can approve a sandbox payment, so link to the simulator page. The
 * sandbox names its payment in the UPI payload (tr). It opens in a new tab and this page polls on.
 */
function simulator(section: HTMLElement, upiUrl: string | undefined, ctx: ActionContext): void {
  const m = /[?&]tr=(sbx_pay_[0-9a-f]{8,64})(?:&|$)/.exec(upiUrl || "");
  const base = safeUrl(ctx.simulatorBase, HTTP_SCHEMES);
  if (!m || !base) return;
  const href = base.replace(/\/+$/, "") + "/sandbox/upi/" + m[1];
  section.appendChild(h("p", { class: "pm-help" }, ctx.t("simulatorHelp")));
  section.appendChild(
    h("div", { class: "pm-actions" }, h("a", { class: "pm-btn pm-btn-secondary", href, target: "_blank", rel: "noopener" }, ctx.t("openSimulator"))),
  );
}

function qrBlock(payload: string, ctx: ActionContext): HTMLElement {
  const wrap = h("div", { class: "pm-qr-wrap" });
  try {
    wrap.appendChild(qrToSvg(encodeQr(payload), document, ctx.t("qrLabel")));
  } catch {
    wrap.appendChild(h("p", { class: "pm-error", role: "alert" }, ctx.t("errorGeneric")));
  }
  return wrap;
}

/** Human-friendly app label from an app_specific_urls key (`google_pay` → `Google Pay`). */
function appLabel(key: string): string {
  const known: Record<string, string> = {
    gpay: "Google Pay", google_pay: "Google Pay", googlepay: "Google Pay", tez: "Google Pay",
    phonepe: "PhonePe", paytm: "Paytm", bhim: "BHIM", cred: "CRED", amazonpay: "Amazon Pay",
    amazon_pay: "Amazon Pay", whatsapp: "WhatsApp", mobikwik: "MobiKwik",
  };
  return known[key.toLowerCase()] || key.replace(/[_-]+/g, " ").replace(/\b\w/g, (c) => c.toUpperCase());
}

function upiIntent(section: HTMLElement, f: Record<string, unknown>, ctx: ActionContext): void {
  const { t, platform } = ctx;
  const intentUrl = safeUrl(f.intent_url, ["upi"]);
  const apps = (f.app_specific_urls && typeof f.app_specific_urls === "object" ? f.app_specific_urls : {}) as Record<string, unknown>;

  if (!platform.mobile && intentUrl) {
    // Desktop: UPI apps live on the phone, so suggest scanning the same upi:// payload as a QR.
    section.appendChild(h("p", { class: "pm-help" }, t("desktopIntentHelp")));
    const btn = h("button", { type: "button", class: "pm-btn pm-btn-secondary" }, t("showQr"));
    const holder = h("div", { class: "pm-qr-holder" });
    btn.addEventListener("click", () => {
      if (holder.firstChild) return;
      holder.appendChild(qrBlock(intentUrl, ctx));
      holder.appendChild(h("p", { class: "pm-help" }, t("qrHelp")));
      btn.setAttribute("aria-expanded", "true");
      btn.disabled = true;
      ctx.announce(t("qrHelp"));
    });
    btn.setAttribute("aria-expanded", "false");
    section.appendChild(h("div", { class: "pm-actions" }, btn));
    section.appendChild(holder);
  } else {
    section.appendChild(h("p", { class: "pm-help" }, t("intentHelp")));
  }

  const actions = h("div", { class: "pm-actions" });
  if (intentUrl) {
    actions.appendChild(h("a", { class: "pm-btn", href: intentUrl, "data-app": "upi" }, t("openUpiApp")));
  }
  // App-specific deep links: an app chooser on Android, known app schemes on iOS.
  if (platform.mobile) {
    for (const key of Object.keys(apps)) {
      const url = safeUrl(apps[key], UPI_SCHEMES);
      if (!url) continue;
      actions.appendChild(
        h("a", { class: "pm-btn pm-btn-secondary", href: url, "data-app": key }, t("openApp", { app: appLabel(key) })),
      );
    }
  }
  if (actions.firstChild) section.appendChild(actions);
  simulator(section, intentUrl || undefined, ctx);
  const tm = timer(ctx, str(f.expires_at));
  if (tm) section.appendChild(tm);
}

function upiQr(section: HTMLElement, f: Record<string, unknown>, ctx: ActionContext): void {
  const { t } = ctx;
  const payload = str(f.qr_payload);
  section.appendChild(h("p", { class: "pm-help" }, t("qrHelp")));
  if (payload) {
    section.appendChild(qrBlock(payload, ctx));
  } else {
    // Fallback only when no payload was supplied: a provider-hosted image over https.
    const img = safeUrl(f.qr_image_url, ["https"]);
    if (img) section.appendChild(h("img", { class: "pm-qr", src: img, alt: t("qrLabel") }));
  }
  simulator(section, payload, ctx);
  const tm = timer(ctx, str(f.expires_at));
  if (tm) section.appendChild(tm);
}

function upiCollect(section: HTMLElement, f: Record<string, unknown>, ctx: ActionContext): void {
  section.appendChild(h("p", { class: "pm-help" }, ctx.t("collectHelp", { vpa: str(f.vpa_masked) || "UPI" })));
  const tm = timer(ctx, str(f.expires_at));
  if (tm) section.appendChild(tm);
}

function anotherButton(ctx: ActionContext): HTMLElement | null {
  if (!ctx.another) return null;
  const btn = h("button", { type: "button", class: "pm-btn pm-btn-secondary" }, ctx.t("tryAnother"));
  btn.addEventListener("click", ctx.another);
  return btn;
}

function redirect(section: HTMLElement, f: Record<string, unknown>, ctx: ActionContext): void {
  const url = safeUrl(f.url, HTTP_SCHEMES);
  const auto = ctx.auto !== false;
  section.appendChild(h("p", { class: "pm-help" }, ctx.t(auto ? "redirecting" : "redirectAgain")));
  if (!url) {
    section.appendChild(h("p", { class: "pm-error", role: "alert" }, ctx.t("errorGeneric")));
    return;
  }
  const method = String(f.method || "GET").toUpperCase();
  if (method === "POST") {
    // Build the form with DOM APIs; field names/values are set as properties, never parsed as HTML.
    const form = h("form", { method: "post", action: url, class: "pm-redirect-form" });
    const fields = (f.form_fields && typeof f.form_fields === "object" ? f.form_fields : {}) as Record<string, unknown>;
    for (const name of Object.keys(fields)) {
      const input = document.createElement("input");
      input.type = "hidden";
      input.name = name;
      input.value = fields[name] == null ? "" : String(fields[name]);
      form.appendChild(input);
    }
    // Visible fallback if auto-submit is blocked.
    form.appendChild(h("button", { type: "submit", class: "pm-btn" }, ctx.t("continue")));
    section.appendChild(form);
    setTimeout(() => {
      if (auto && form.isConnected) nav.submit(form);
    }, 0);
  } else {
    section.appendChild(h("div", { class: "pm-actions" }, h("a", { class: "pm-btn", href: url }, ctx.t("continue"))));
    setTimeout(() => {
      if (auto && section.isConnected) nav.assign(url);
    }, 0);
  }
  const other = anotherButton(ctx);
  if (other) section.appendChild(h("div", { class: "pm-actions" }, other));
}

function sdkHandoff(section: HTMLElement, f: Record<string, unknown>, ctx: ActionContext): void {
  const status = h("p", { class: "pm-help" }, ctx.t("handoffLoading"));
  const mount = h("div", { class: "pm-handoff", id: uid("handoff"), "data-provider": String(f.provider || "") });
  section.appendChild(status);
  section.appendChild(mount);
  const again = h("button", { type: "button", class: "pm-btn" }, ctx.t("handoffAgain"));
  const actions = h("div", { class: "pm-actions" }, again, anotherButton(ctx));
  let disposed = false;
  let dispose: (() => void) | undefined;
  ctx.onDispose(() => {
    disposed = true;
    dispose?.();
  });
  // Without a payment the customer needs a way on: the form again, or another method.
  const stopped = (key: "handoffClosed" | "handoffFailed") => {
    if (disposed) return;
    status.textContent = ctx.t(key);
    status.className = key === "handoffFailed" ? "pm-error" : "pm-help";
    section.appendChild(actions);
    ctx.announce(ctx.t(key));
  };
  const open = () => {
    dispose?.();
    dispose = undefined;
    clear(mount);
    actions.remove();
    status.className = "pm-help";
    status.textContent = ctx.t("handoffLoading");
    let ended = false;
    const end = (unfinished?: boolean) => {
      if (ended) return;
      ended = true;
      if (unfinished) stopped("handoffClosed");
      ctx.pollNow();
    };
    runHandoff(mount, f, { onDone: end, onCancel: () => end(true), onError: () => stopped("handoffFailed") }).then(
      (d) => {
        if (disposed) return d();
        dispose = d;
        if (!ended && !actions.isConnected) status.textContent = ctx.t("waiting");
      },
      () => stopped("handoffFailed"),
    );
  };
  again.addEventListener("click", open);
  open();
}

function bankTransfer(section: HTMLElement, f: Record<string, unknown>, ctx: ActionContext): void {
  const { t } = ctx;
  section.appendChild(h("p", { class: "pm-help" }, t("bankTransferHelp")));
  const dl = h("dl", { class: "pm-dl" });
  const rows: Array<[string, unknown]> = [
    [t("beneficiary"), f.beneficiary_name ?? f.account_name],
    [t("bankName"), f.bank_name],
    [t("accountNumber"), f.account_number],
    [t("ifsc"), f.ifsc],
    [t("routing"), f.routing],
    [t("reference"), f.reference],
    [t("amount"), f.amount_display],
  ];
  for (const [label, raw] of rows) {
    const value = str(raw);
    if (!value) continue;
    const copy = h("button", { type: "button", class: "pm-btn pm-btn-secondary", "aria-label": `${t("copy")} ${label}` }, t("copy"));
    copy.addEventListener("click", () => {
      const clip = navigator.clipboard;
      if (clip && clip.writeText) clip.writeText(value).then(() => ctx.announce(t("copied", { label })), () => undefined);
    });
    dl.appendChild(h("dt", null, label));
    dl.appendChild(h("dd", null, value));
    dl.appendChild(h("div", null, copy));
  }
  section.appendChild(dl);
  const tm = timer(ctx, str(f.expires_at));
  if (tm) section.appendChild(tm);
}

function awaitOtp(section: HTMLElement, f: Record<string, unknown>, ctx: ActionContext): void {
  const { t } = ctx;
  const len = Math.min(10, Math.max(4, Number(f.otp_length) || 6));
  const id = uid("otp");
  const errId = uid("otp-err");
  const input = h("input", {
    id,
    class: "pm-input",
    type: "text",
    inputmode: "numeric",
    autocomplete: "one-time-code",
    pattern: `[0-9]{${len}}`,
    maxlength: len,
    required: true,
    "aria-describedby": errId,
  });
  const err = h("p", { id: errId, class: "pm-error", role: "alert", hidden: true });
  const submit = h("button", { type: "submit", class: "pm-btn" }, t("otpSubmit"));
  const form = h(
    "form",
    { class: "pm-otp", novalidate: true },
    h("div", { class: "pm-field" }, h("label", { for: id }, t("otpLabel", { n: len })), input),
    err,
    h("div", { class: "pm-actions" }, submit),
  );
  form.addEventListener("submit", (ev) => {
    ev.preventDefault();
    const v = input.value.trim();
    if (!new RegExp(`^[0-9]{${len}}$`).test(v)) {
      err.textContent = t("otpInvalid", { n: len });
      err.hidden = false;
      input.setAttribute("aria-invalid", "true");
      input.focus();
      return;
    }
    err.hidden = true;
    input.removeAttribute("aria-invalid");
    submit.disabled = true;
    ctx.submitOtp(v).finally(() => (submit.disabled = false));
  });

  const resendAfter = Number(f.resend_after);
  if (Number.isFinite(resendAfter) && resendAfter >= 0) {
    const resend = h("button", { type: "button", class: "pm-btn pm-btn-secondary", disabled: resendAfter > 0 }, t("otpResend"));
    const until = new Date(Date.now() + resendAfter * 1000).toISOString();
    if (resendAfter > 0) {
      ctx.onDispose(
        countdown(
          until,
          (ms) => (resend.textContent = ms > 0 ? t("otpResendIn", { time: formatDuration(ms) }) : t("otpResend")),
          () => (resend.disabled = false),
        ),
      );
    }
    resend.addEventListener("click", () => {
      resend.disabled = true;
      ctx.resendOtp().catch(() => (resend.disabled = false));
    });
    form.querySelector(".pm-actions")!.appendChild(resend);
  }
  section.appendChild(form);
}
