// @vitest-environment node
import { readFileSync } from "node:fs";
import { JSDOM } from "jsdom";
import { beforeEach, describe, expect, it } from "vitest";

// page.js of the hosted pages (internal/checkout/assets): what it keeps in the tab and where it
// sends the browser. jsdom cannot navigate, so window.location is replaced inside the script.
const script = readFileSync(new URL("../../../internal/checkout/assets/page.js", import.meta.url), "utf8").replaceAll("window.location", "window.fakeLocation");

const CS = "cs_01JDA6S4W5Y7Q8Z9X0V1B2N3M4";
const SECRET = `${CS}_secret_abcDEF123`;

let tab: Record<string, string>;
beforeEach(() => {
  tab = {};
});

/** Loads a page into the tab; its sessionStorage is carried over. */
function load(data: Record<string, string>, body = "") {
  const attrs = Object.entries(data).map(([k, v]) => `data-${k}="${v.replaceAll("&", "&amp;")}"`).join(" ");
  const dom = new JSDOM(`<div id="pm-root" ${attrs}><div id="pm-live"></div>${body}</div>`, { url: "https://pay.example/", runScripts: "outside-only", pretendToBeVisual: true });
  const win = dom.window;
  for (const [k, v] of Object.entries(tab)) win.sessionStorage.setItem(k, v);
  const went: string[] = [];
  const requests: { url: string; headers: Record<string, string>; answer: (status: number, body: unknown) => void }[] = [];
  class FakeXHR {
    readyState = 0;
    status = 0;
    responseText = "";
    onreadystatechange = () => {};
    private url = "";
    private headers: Record<string, string> = {};
    open(_m: string, url: string) {
      this.url = url;
    }
    setRequestHeader(k: string, v: string) {
      this.headers[k] = v;
    }
    send() {
      requests.push({
        url: this.url,
        headers: this.headers,
        answer: (status, b) => {
          Object.assign(this, { readyState: 4, status, responseText: JSON.stringify(b) });
          this.onreadystatechange();
        },
      });
    }
  }
  Object.assign(win, { fakeLocation: { replace: (u: string) => went.push(u), assign: (u: string) => went.push(u) }, XMLHttpRequest: FakeXHR });
  win.eval(script);
  const save = () => {
    tab = {};
    for (let i = 0; i < win.sessionStorage.length; i++) tab[win.sessionStorage.key(i)!] = win.sessionStorage.getItem(win.sessionStorage.key(i)!)!;
  };
  save();
  return { doc: win.document, went, requests, poll: () => win.document.dispatchEvent(new win.Event("visibilitychange")) };
}

const sessionPage = { kind: "session", "session-id": CS, "session-status": "open", "client-secret": SECRET };

describe("hosted page script", () => {
  it("reopens a page whose cookie is gone, once, and keeps the other parameters", () => {
    load(sessionPage);
    const lost = { kind: "lost", "session-id": CS, "reload-href": `/checkout/${CS}?utm=1` };
    expect(load(lost).went).toEqual([`/checkout/${CS}?utm=1&client_secret=${SECRET}`]);
    // Still lost: the page explains itself instead of looping.
    expect(load(lost).went).toEqual([]);

    load({ kind: "payment", "payment-id": "pay_1", "client-secret": "tok_-1" });
    expect(load({ kind: "lost", "payment-id": "pay_1", "reload-href": "/checkout/pay/pay_1" }).went).toEqual(["/checkout/pay/pay_1?token=tok_-1"]);
  });

  it("does nothing in a tab that never had the secret", () => {
    expect(load({ kind: "lost", "session-id": CS, "reload-href": `/checkout/${CS}` }).went).toEqual([]);
  });

  it("forgets the secret once there is a result", () => {
    load(sessionPage);
    expect(Object.values(tab)).toContain(SECRET);
    load({ ...sessionPage, "session-status": "complete", done: "1" });
    expect(Object.values(tab)).not.toContain(SECRET);
  });

  it("offers another method without the secret in the link", () => {
    const failed = { kind: "payment", "payment-id": "pay_1", "client-secret": "tok", done: "1" };
    const link = `<a id="pm-again" href="#" data-session-id="${CS}" data-href="/checkout/${CS}" hidden></a>`;
    expect(load(failed, link).doc.getElementById("pm-again")!.hidden).toBe(true);
    load(sessionPage);
    const a = load(failed, link).doc.getElementById("pm-again")!;
    expect(a.hidden).toBe(false);
    expect(a.getAttribute("href")).toBe(`/checkout/${CS}`);
  });

  it("polls with the token in a header and reloads when the status changes", () => {
    const p = load({ kind: "payment", poll: "slow", "poll-src": "/checkout/pay/pay_1/status", "payment-id": "pay_1", "payment-status": "processing",
      "client-secret": "tok", "reload-href": "/checkout/pay/pay_1" });
    p.poll();
    expect(p.requests).toHaveLength(1);
    expect(p.requests[0].url).toBe("/checkout/pay/pay_1/status");
    expect(p.requests[0].headers["PayMesh-Client-Secret"]).toBe("tok");
    p.requests[0].answer(200, { id: "pay_1", status: "succeeded" });
    expect(p.went).toEqual(["/checkout/pay/pay_1"]);
  });
});
