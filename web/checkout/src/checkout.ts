/**
 * Checkout controller: loads the public session, renders method selection, starts payment,
 * renders next actions and polls PayMesh until the payment reaches a terminal state.
 *
 * The browser outcome is never authoritative. `onComplete` is a hint; merchants confirm the
 * payment server-side (GET /v1/payments/{id} or a verified webhook) before fulfilment.
 */

import { CheckoutApi, CheckoutApiError } from "./api";
import { clear, h, uid } from "./dom";
import { failureKey, resolveLocale, translator, type StringKey, type Translate } from "./i18n";
import { renderNextAction } from "./next-actions";
import { installStyles } from "./styles";
import type {
  CheckoutHandle,
  CheckoutOptions,
  EligibleMethod,
  NextAction,
  PublicPayment,
  PublicSession,
} from "./types";
import { detectPlatform, formatAmount, sessionIdFromSecret, uuidv4, type Platform } from "./util";

/** Default method order for INR (spec 10.9); merchants override with `method_order`. */
export const DEFAULT_METHOD_ORDER = ["upi", "card", "netbanking", "wallet", "emi", "bnpl", "paylater"];

const SUCCESS_STATUSES = ["succeeded", "authorized"];
const FAILURE_STATUSES = ["failed", "cancelled", "expired"];
const TERMINAL_SESSION_STATUSES = ["complete", "expired", "cancelled"];

/** Poll backoff: 2 s, ×1.5 per poll, capped at 5 s. */
export const POLL_INITIAL_MS = 2000;
export const POLL_MAX_MS = 5000;
const PAY_RETRIES = 2;

export function orderMethods(eligible: EligibleMethod[], methodOrder?: string[]): EligibleMethod[] {
  const order = (methodOrder || []).concat(DEFAULT_METHOD_ORDER);
  const rank = (t: string) => {
    const i = order.indexOf(t);
    return i < 0 ? order.length : i;
  };
  return eligible
    .map((m, i) => ({ m, i }))
    .sort((a, b) => rank(a.m.type) - rank(b.m.type) || a.i - b.i)
    .map((x) => x.m);
}

/** Preferred UPI flow order: intent on mobile, QR on desktop, collect last (spec 10.2.4). */
function upiFlows(flows: string[] | undefined, platform: Platform): string[] {
  const pref = platform.mobile ? ["intent", "qr", "collect"] : ["qr", "intent", "collect"];
  const offered = flows && flows.length ? flows : [pref[0]];
  return pref.filter((f) => offered.includes(f)).concat(offered.filter((f) => !pref.includes(f)));
}

export function buildPaymentMethod(type: string, sel: { flow?: string; vpa?: string; bank?: string }): Record<string, unknown> {
  switch (type) {
    case "upi": {
      const upi: Record<string, string> = { flow: sel.flow || "intent" };
      if (sel.flow === "collect" && sel.vpa) upi.vpa = sel.vpa;
      return { type, upi };
    }
    case "card":
      return { type, card: { provider_hosted: true } };
    case "netbanking":
      return { type, netbanking: { bank_code: sel.bank } };
    case "emi":
      return sel.flow ? { type, emi: { kind: sel.flow } } : { type };
    case "bank_transfer":
      return sel.flow ? { type, bank_transfer: { kind: sel.flow } } : { type };
    default:
      return { type };
  }
}

const VPA_RE = /^[a-zA-Z0-9._-]{2,256}@[a-zA-Z][a-zA-Z0-9.-]{1,64}$/;

type View = "loading" | "methods" | "action" | "processing" | "success" | "failure" | "closed" | "error";

export function mountCheckout(opts: CheckoutOptions): CheckoutHandle {
  const container = typeof opts.container === "string" ? document.querySelector<HTMLElement>(opts.container) : opts.container;
  if (!container) throw new TypeError("PayMesh.checkout: container not found");
  const sessionId = opts.sessionId || sessionIdFromSecret(opts.clientSecret);
  if (!sessionId) throw new TypeError("PayMesh.checkout: clientSecret must look like cs_<id>_secret_<value>");
  if (opts.publishableKey && !/^pk_(test|live)_/.test(opts.publishableKey)) {
    throw new TypeError("PayMesh.checkout: publishableKey must be a pk_test_ or pk_live_ key");
  }
  const fetchImpl = opts.fetch || window.fetch.bind(window);
  const api = new CheckoutApi({
    baseUrl: opts.baseUrl || window.location.origin,
    sessionId,
    clientSecret: opts.clientSecret,
    publishableKey: opts.publishableKey,
    fetchImpl,
  });
  const platform = detectPlatform();
  let locale = resolveLocale(opts.locale, navigator.language);
  let t: Translate = translator(locale);

  installStyles(document, opts.stylesheetUrl);

  // ---- skeleton ----
  const titleId = uid("title");
  const root = h("div", { class: "pm-checkout", role: "region", "aria-labelledby": titleId, lang: locale });
  const amountLabel = h("span", { id: titleId });
  const amountValue = h("strong");
  const header = h("p", { class: "pm-amount" }, amountLabel, amountValue);
  const live = h("div", { class: "pm-sr", role: "status", "aria-live": "polite", "aria-atomic": "true" });
  const panel = h("div", { class: "pm-panel" });
  root.append(header, live, panel);
  clear(container);
  container.appendChild(root);

  // ---- state ----
  let session: PublicSession | null = null;
  let view: View = "loading";
  let disposers: Array<() => void> = [];
  let actionKey: string | null = null;
  let pollTimer: ReturnType<typeof setTimeout> | null = null;
  let pollDelay = POLL_INITIAL_MS;
  let pollInFlight = false;
  let destroyed = false;
  let completed = false;
  let pending: { methodKey: string; key: string } | null = null;
  let passed: string | null = null; // the open next action the customer left to choose another method
  let clicked = false; // the next action answers a click on Pay

  const announce = (msg: string) => {
    live.textContent = msg;
  };

  const setView = (next: View, ...children: Array<Node | null>) => {
    disposers.forEach((d) => {
      try {
        d();
      } catch {
        /* ignore */
      }
    });
    disposers = [];
    view = next;
    clear(panel);
    for (const c of children) if (c) panel.appendChild(c);
  };

  const focusHeading = () => {
    const heading = panel.querySelector<HTMLElement>("[data-focus]");
    if (heading) heading.focus();
  };

  const heading = (key: StringKey, cls = "pm-heading") => h("h2", { class: cls, tabindex: -1, "data-focus": true }, t(key));

  const complete = (paymentId: string | null, status: string) => {
    if (completed) return;
    completed = true;
    try {
      opts.onComplete?.({ paymentId, status });
    } catch {
      /* merchant callback errors must not break the UI */
    }
  };

  const reportError = (e: unknown) => {
    const err = e instanceof CheckoutApiError ? e : null;
    try {
      opts.onError?.({
        code: err ? err.code : "client_error",
        message: err ? err.message : String((e as Error)?.message || e),
        requestId: err?.requestId,
        status: err?.status,
      });
    } catch {
      /* ignore */
    }
  };

  // ---- polling ----
  const stopPolling = () => {
    if (pollTimer) clearTimeout(pollTimer);
    pollTimer = null;
  };

  const poll = () => {
    pollTimer = null;
    if (destroyed || pollInFlight) return;
    pollInFlight = true;
    api
      .getSession()
      .then((s) => {
        pollInFlight = false;
        pollDelay = Math.min(POLL_MAX_MS, Math.round(pollDelay * 1.5));
        apply(s);
      })
      .catch((e) => {
        pollInFlight = false;
        if (destroyed) return;
        if (e instanceof CheckoutApiError && !e.transient) {
          fatal(e);
          return;
        }
        pollDelay = Math.min(POLL_MAX_MS, Math.round(pollDelay * 1.5));
        ensurePolling();
      });
  };

  const ensurePolling = () => {
    if (destroyed || pollTimer || pollInFlight) return;
    pollTimer = setTimeout(poll, pollDelay);
  };

  const pollNow = () => {
    if (destroyed || view === "success" || view === "closed") return;
    stopPolling();
    pollDelay = POLL_INITIAL_MS;
    poll();
  };

  const onVisibility = () => {
    // Returning from a UPI app or provider tab: check immediately.
    if (document.visibilityState === "visible" && pollTimer) pollNow();
  };
  document.addEventListener("visibilitychange", onVisibility);

  // ---- views ----
  const showLoading = () => setView("loading", h("p", { class: "pm-help" }, t("loading")));

  const fatal = (e: unknown) => {
    stopPolling();
    reportError(e);
    const retry = h("button", { type: "button", class: "pm-btn" }, t("retry"));
    retry.addEventListener("click", () => {
      showLoading();
      load();
    });
    const msg = e instanceof CheckoutApiError && e.status === 0 ? t("errorNetwork") : t("errorLoad");
    setView("error", h("p", { class: "pm-error", role: "alert" }, msg), h("div", { class: "pm-actions" }, retry));
    announce(msg);
  };

  const showMethods = () => {
    if (!session) return;
    actionKey = null;
    const methods = orderMethods(session.eligible_methods || [], session.method_order);
    if (!methods.length) {
      const msg = t("noMethods");
      const retry = h("button", { type: "button", class: "pm-btn" }, t("retry"));
      retry.addEventListener("click", () => {
        showLoading();
        load();
      });
      setView("methods", h("p", { class: "pm-error", role: "alert" }, msg), h("div", { class: "pm-actions" }, retry));
      announce(msg);
      return reportError(new CheckoutApiError("no eligible payment method", 200, "no_eligible_methods"));
    }
    const form = h("form", { class: "pm-methods", novalidate: true });
    const legend = h("legend", null, t("chooseMethod"));
    const fieldset = h("fieldset", { class: "pm-fieldset" }, legend);
    const optionsBox = h("div", { class: "pm-suboptions" });
    const formError = h("p", { class: "pm-error", role: "alert", hidden: true });
    const amountText = formatAmount(session.amount, session.currency, locale);
    const payBtn = h("button", { type: "submit", class: "pm-btn pm-btn-block" }, t("pay", { amount: amountText }));
    const name = uid("method");
    let selected: EligibleMethod | null = methods[0] || null;
    let readSelection: () => { flow?: string; vpa?: string; bank?: string } | null = () => ({});

    const renderSubOptions = () => {
      clear(optionsBox);
      formError.hidden = true;
      readSelection = () => ({});
      if (!selected) return;
      const m = selected;
      if (m.type === "upi") {
        const flows = upiFlows(m.flows, platform);
        let flow = flows[0];
        const vpaId = uid("vpa");
        const vpaErr = uid("vpa-err");
        const vpaInput = h("input", {
          id: vpaId,
          class: "pm-input",
          type: "text",
          inputmode: "email",
          autocomplete: "off",
          autocapitalize: "none",
          spellcheck: "false",
          "aria-describedby": vpaErr,
        });
        const vpaError = h("p", { id: vpaErr, class: "pm-error", hidden: true });
        const vpaField = h("div", { class: "pm-field", hidden: flow !== "collect" }, h("label", { for: vpaId }, t("vpaLabel")), vpaInput, vpaError);
        if (flows.length > 1) {
          const fs = h("fieldset", { class: "pm-fieldset" }, h("legend", null, t("upiFlow")));
          const flowName = uid("flow");
          flows.forEach((fl, i) => {
            const id = uid("flow");
            const radio = h("input", { type: "radio", name: flowName, id, value: fl, checked: i === 0 });
            radio.addEventListener("change", () => {
              flow = fl;
              vpaField.hidden = fl !== "collect";
            });
            fs.appendChild(h("div", { class: "pm-option" }, radio, h("label", { for: id }, flowLabel(fl))));
          });
          optionsBox.appendChild(fs);
        }
        optionsBox.appendChild(vpaField);
        readSelection = () => {
          if (flow !== "collect") return { flow };
          const v = vpaInput.value.trim();
          if (!VPA_RE.test(v)) {
            vpaError.textContent = t("vpaInvalid");
            vpaError.hidden = false;
            vpaInput.setAttribute("aria-invalid", "true");
            vpaInput.focus();
            return null;
          }
          vpaError.hidden = true;
          vpaInput.removeAttribute("aria-invalid");
          return { flow, vpa: v };
        };
      } else if (m.type === "netbanking") {
        const id = uid("bank");
        const errId = uid("bank-err");
        const select = h("select", { id, class: "pm-select", required: true, "aria-describedby": errId });
        select.appendChild(h("option", { value: "" }, t("bankPlaceholder")));
        for (const b of m.banks || []) {
          // Unavailable banks stay visible (disabled) with an explicit text label, not colour.
          const opt = h(
            "option",
            { value: b.code, disabled: b.available === false },
            b.available === false ? t("bankUnavailable", { name: b.name }) : b.name,
          );
          select.appendChild(opt);
        }
        const err = h("p", { id: errId, class: "pm-error", hidden: true });
        optionsBox.appendChild(h("div", { class: "pm-field" }, h("label", { for: id }, t("bankLabel")), select, err));
        readSelection = () => {
          const bank = select.value;
          const ok = !!bank && (m.banks || []).some((b) => b.code === bank && b.available !== false);
          if (!ok) {
            err.textContent = t("bankRequired");
            err.hidden = false;
            select.setAttribute("aria-invalid", "true");
            select.focus();
            return null;
          }
          err.hidden = true;
          select.removeAttribute("aria-invalid");
          return { bank };
        };
      } else if ((m.type === "emi" || m.type === "bank_transfer") && m.flows && m.flows.length) {
        let flow = m.flows[0];
        if (m.flows.length > 1) {
          const fs = h("fieldset", { class: "pm-fieldset" }, h("legend", null, t(m.type === "emi" ? "emiKind" : "transferKind")));
          const flowName = uid("flow");
          m.flows.forEach((fl, i) => {
            const id = uid("flow");
            const radio = h("input", { type: "radio", name: flowName, id, value: fl, checked: i === 0 });
            radio.addEventListener("change", () => (flow = fl));
            fs.appendChild(h("div", { class: "pm-option" }, radio, h("label", { for: id }, flowLabel(fl))));
          });
          optionsBox.appendChild(fs);
        }
        readSelection = () => ({ flow });
      }
    };

    methods.forEach((m, i) => {
      const id = uid("m");
      const radio = h("input", { type: "radio", name, id, value: m.type, checked: i === 0 });
      radio.addEventListener("change", () => {
        selected = m;
        renderSubOptions();
      });
      fieldset.appendChild(h("div", { class: "pm-option" }, radio, h("label", { for: id }, methodLabel(m.type))));
    });

    form.addEventListener("submit", (ev) => {
      ev.preventDefault();
      if (!selected || payBtn.disabled) return;
      const sel = readSelection();
      if (!sel) return;
      const pm = buildPaymentMethod(selected.type, sel);
      payBtn.disabled = true;
      formError.hidden = true;
      announce(t("paying"));
      startPay(pm).then((err) => {
        if (destroyed || !err) return;
        payBtn.disabled = false;
        formError.textContent = err;
        formError.hidden = false;
        announce(err);
      });
    });

    form.append(fieldset, optionsBox, formError, payBtn);
    setView("methods", form);
    renderSubOptions();
  };

  const methodLabel = (type: string) => {
    const key = ("method_" + type) as StringKey;
    const s = t(key);
    return s === key ? type : s;
  };
  const flowLabel = (flow: string) => {
    const key = ("flow_" + flow) as StringKey;
    const s = t(key);
    return s === key ? flow : s;
  };

  /** Whether this tab has not opened the action yet, so a page reached with Back does not leave again. */
  const firstTime = (key: string): boolean => {
    let n = 0;
    for (let i = 0; i < key.length; i++) n = (n * 31 + key.charCodeAt(i)) | 0;
    const name = `pm_cont:${session?.payment?.id}:${n}`;
    try {
      const first = !sessionStorage.getItem(name);
      sessionStorage.setItem(name, "1");
      return first;
    } catch {
      return true; // storage disabled
    }
  };

  const chooseAnother = () => {
    passed = actionKey;
    pending = null;
    showMethods();
    panel.querySelector<HTMLInputElement>("input[type=radio]")?.focus();
    ensurePolling(); // the open payment can still succeed
  };

  const showAction = (na: NextAction, isFailover: boolean, note?: StringKey) => {
    actionKey = JSON.stringify(na);
    passed = null;
    const head = h("h2", { class: "pm-heading", tabindex: -1, "data-focus": true }, isFailover ? t("newAction") : t("waiting"));
    // The new view's disposers are collected separately: setView() disposes the previous view.
    const fresh: Array<() => void> = [];
    const node = renderNextAction(na, {
      t,
      platform,
      announce,
      pollNow,
      onDispose: (fn) => fresh.push(fn),
      submitOtp: (otp) => otpCall({ otp }),
      resendOtp: () => otpCall({ resend: true }),
      simulatorBase: session?.livemode === false ? opts.baseUrl || window.location.origin : undefined,
      auto: na.type === "redirect" && !note && (firstTime(actionKey) || clicked),
      another: (session?.eligible_methods || []).length > 1 ? chooseAnother : undefined,
    });
    setView("action", head, note ? h("p", { class: "pm-error" }, t(note)) : null, node);
    disposers = fresh;
    announce(t(note || (isFailover ? "newAction" : "waiting")));
    if (isFailover) focusHeading();
  };

  const otpCall = async (body: { otp?: string; resend?: boolean }) => {
    try {
      const res = await api.submitOtp(body, uuidv4());
      handlePayResponse(res);
    } catch (e) {
      announce(e instanceof CheckoutApiError && e.status === 0 ? t("errorNetwork") : t("errorGeneric"));
      throw e;
    }
  };

  const showProcessing = (key: StringKey = "processing") => {
    actionKey = null;
    setView("processing", heading("waiting"), h("p", { class: "pm-help" }, t(key)));
    announce(t(key));
  };

  const showSuccess = (p: PublicPayment) => {
    stopPolling();
    const key: StringKey = p.status === "authorized" ? "authorized" : "succeeded";
    setView("success", heading(key, "pm-heading pm-success"));
    announce(t(key));
    focusHeading();
    complete(p.id, p.status);
  };

  const showFailure = (p: PublicPayment) => {
    stopPolling();
    const fk = failureKey(p.failure_code);
    const head: StringKey = p.status === "cancelled" ? "cancelled" : "failed";
    const btn = h("button", { type: "button", class: "pm-btn" }, t("tryAnother"));
    btn.addEventListener("click", () => {
      pending = null;
      showMethods();
      const first = panel.querySelector<HTMLInputElement>("input[type=radio]");
      if (first) first.focus();
    });
    setView(
      "failure",
      heading(head, "pm-heading pm-failure"),
      fk ? h("p", { class: "pm-help" }, t(fk)) : null,
      h("div", { class: "pm-actions" }, btn),
    );
    announce(t(head) + (fk ? " " + t(fk) : ""));
    focusHeading();
  };

  const showClosed = (status: string) => {
    stopPolling();
    const key: StringKey = status === "expired" ? "sessionExpired" : status === "complete" ? "sessionComplete" : "sessionClosed";
    setView("closed", heading(key));
    announce(t(key));
    focusHeading();
  };

  // ---- state application ----
  const apply = (s: PublicSession, note?: StringKey) => {
    if (destroyed) return;
    const first = !session;
    session = s;
    if (first) {
      locale = resolveLocale(opts.locale, s.ui?.locale, navigator.language);
      t = translator(locale);
      root.setAttribute("lang", locale);
      const color = s.ui?.theme?.primary_color;
      if (color && /^#[0-9a-fA-F]{3,8}$/.test(color)) root.style.setProperty("--pm-primary", color); // CSSOM, CSP-safe
    }
    amountLabel.textContent = t("amountDue");
    amountValue.textContent = formatAmount(s.amount, s.currency, locale);

    const p = s.payment || null;
    if (p && SUCCESS_STATUSES.includes(p.status)) return showSuccess(p);
    if (TERMINAL_SESSION_STATUSES.includes(s.status)) {
      showClosed(s.status);
      return complete(p ? p.id : null, p ? p.status : s.status);
    }
    if (!p || p.status === "created") {
      stopPolling();
      if (view !== "methods") showMethods();
      return;
    }
    if (FAILURE_STATUSES.includes(p.status)) {
      if (passed && view === "methods") stopPolling(); // already choosing another method
      else if (view !== "failure") showFailure(p);
      return;
    }
    if (p.status === "requires_customer_action" && p.next_action && p.next_action.type) {
      const key = JSON.stringify(p.next_action);
      // Interactive failover: same payment, new next_action → re-render.
      if (key !== actionKey && key !== passed) showAction(p.next_action, actionKey !== null || view === "processing", note);
    } else if (view !== "processing") {
      showProcessing(p.outcome_uncertain ? "processing" : "waiting");
    }
    ensurePolling();
  };

  const handlePayResponse = (res: PublicSession | PublicPayment) => {
    if (!session) return;
    const isSession = res && ((res as PublicSession).object === "checkout_session_public" || "eligible_methods" in res);
    pollDelay = POLL_INITIAL_MS;
    if (isSession) {
      apply(res as PublicSession);
    } else {
      const p = res as PublicPayment;
      apply({
        ...session,
        payment: { id: p.id, status: p.status, next_action: p.next_action, failure_code: p.failure_code, outcome_uncertain: p.outcome_uncertain },
      });
    }
  };

  const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

  /** Pays with one Idempotency-Key per click; the key is reused for retries of the same click. */
  const startPay = async (pm: Record<string, unknown>): Promise<string | null> => {
    const methodKey = JSON.stringify(pm);
    if (!pending || pending.methodKey !== methodKey) pending = { methodKey, key: uuidv4() };
    const key = pending.key;
    for (let attempt = 0; ; attempt++) {
      try {
        const res = await api.pay(pm, key);
        pending = passed = null;
        clicked = true;
        if (!destroyed) handlePayResponse(res);
        clicked = false;
        return view === "methods" ? t("errorGeneric") : null;
      } catch (e) {
        if (destroyed) return null;
        const err = e instanceof CheckoutApiError ? e : null;
        if (err && err.transient && attempt < PAY_RETRIES) {
          await sleep(Math.min(4000, 500 * Math.pow(2, attempt)) + Math.random() * 250);
          continue;
        }
        // Keep the key after a transient failure so the customer's "Pay" retry is idempotent.
        if (!err || !err.transient) pending = null;
        if (err && (err.status === 401 || err.status === 403 || err.status === 404)) {
          fatal(err);
          return null;
        }
        if (err && err.status === 0) return t("errorNetwork");
        if (err && err.status === 409 && !err.transient) {
          // Paid or closed in another tab, or the open payment cannot be replaced: show what is true now.
          const s = await api.getSession().catch(() => null);
          if (destroyed) return null;
          passed = null;
          if (s) apply(s, "stillOpen");
          if (view !== "methods" && view !== "failure") return null;
          if (err.code === "checkout_session_closed") {
            reportError(err);
            showClosed("closed");
            return null;
          }
        }
        const fk = failureKey(err?.code);
        return fk ? t(fk) : t("errorGeneric");
      }
    }
  };

  const load = () => {
    api.getSession().then((s) => apply(s), (e) => {
      if (!destroyed) fatal(e);
    });
  };

  amountLabel.textContent = t("amountDue");
  showLoading();
  load();

  return {
    refresh: pollNow,
    destroy() {
      destroyed = true;
      stopPolling();
      document.removeEventListener("visibilitychange", onVisibility);
      setView("loading");
      clear(container);
    },
  };
}
