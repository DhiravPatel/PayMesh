import { describe, expect, it } from "vitest";
import { Page } from "../src/index.js";
import { client } from "./helpers.js";

const list = (ids: string[], has_more: boolean, next_cursor: string | null) => ({
  status: 200,
  body: { object: "list", data: ids.map((id) => ({ id, object: "payment" })), has_more, next_cursor },
});

describe("pagination", () => {
  it("await returns the first page only", async () => {
    const { paymesh, calls } = client([list(["pay_1", "pay_2"], true, "pay_2")]);
    const page = await paymesh.payments.list({ limit: 2 });
    expect(page).toBeInstanceOf(Page);
    expect(page.data.map((p) => p.id)).toEqual(["pay_1", "pay_2"]);
    expect(page.has_more).toBe(true);
    expect(page.next_cursor).toBe("pay_2");
    expect(page.lastResponse?.status).toBe(200);
    expect(calls).toHaveLength(1);
  });

  it("for await auto-pages with starting_after = next_cursor and keeps filters", async () => {
    const { paymesh, calls } = client([
      list(["pay_1", "pay_2"], true, "cur_a"),
      list(["pay_3", "pay_4"], true, "cur_b"),
      list(["pay_5"], false, null),
    ]);
    const ids: string[] = [];
    for await (const p of paymesh.payments.list({ limit: 2, status: "succeeded" })) ids.push(p.id);
    expect(ids).toEqual(["pay_1", "pay_2", "pay_3", "pay_4", "pay_5"]);
    expect(calls).toHaveLength(3);
    expect(calls[0]!.url.searchParams.get("starting_after")).toBeNull();
    expect(calls[1]!.url.searchParams.get("starting_after")).toBe("cur_a");
    expect(calls[2]!.url.searchParams.get("starting_after")).toBe("cur_b");
    for (const c of calls) {
      expect(c.url.searchParams.get("status")).toBe("succeeded");
      expect(c.url.searchParams.get("limit")).toBe("2");
    }
  });

  it("auto-pages coupons with their filters", async () => {
    const { paymesh, calls } = client([list(["cpn_1"], true, "cpn_1"), list(["cpn_2"], false, null)]);
    const all = await paymesh.coupons.list({ active: true, code: "welcome10" }).toArray();
    expect(all.map((c) => c.id)).toEqual(["cpn_1", "cpn_2"]);
    expect(calls[1]!.url.pathname).toBe("/v1/coupons");
    expect(calls[1]!.url.searchParams.get("starting_after")).toBe("cpn_1");
    expect(calls[1]!.url.searchParams.get("active")).toBe("true");
    expect(calls[1]!.url.searchParams.get("code")).toBe("welcome10");
  });

  it("falls back to the last item id when next_cursor is missing", async () => {
    const { paymesh, calls } = client([list(["rfd_1", "rfd_2"], true, null), list(["rfd_3"], false, null)]);
    const all = await paymesh.refunds.list({ payment_id: "pay_1" }).toArray();
    expect(all.map((r) => r.id)).toEqual(["rfd_1", "rfd_2", "rfd_3"]);
    expect(calls[1]!.url.searchParams.get("starting_after")).toBe("rfd_2");
    expect(calls[1]!.url.searchParams.get("payment_id")).toBe("pay_1");
  });

  it("lists invoices with filters across pages", async () => {
    const { paymesh, calls } = client([list(["inv_1"], true, "inv_1"), list(["inv_2"], false, null)]);
    const all = await paymesh.invoices.list({ kind: "credit_note", invoice_id: "inv_0", expand: ["customer_pii"] }).toArray();
    expect(all.map((i) => i.id)).toEqual(["inv_1", "inv_2"]);
    expect(calls[1]!.url.pathname).toBe("/v1/invoices");
    expect(calls[1]!.url.searchParams.get("kind")).toBe("credit_note");
    expect(calls[1]!.url.searchParams.get("invoice_id")).toBe("inv_0");
    expect(calls[1]!.url.searchParams.getAll("expand[]")).toEqual(["customer_pii"]);
    expect(calls[1]!.url.searchParams.get("starting_after")).toBe("inv_1");
  });

  it("toArray respects a limit and stops fetching", async () => {
    const { paymesh, calls } = client([list(["a", "b"], true, "b"), list(["c", "d"], true, "d"), list(["e"], false, null)]);
    const items = await paymesh.events.list().toArray({ limit: 3 });
    expect(items.map((e) => e.id)).toEqual(["a", "b", "c"]);
    expect(calls).toHaveLength(2);
  });

  it("manual paging via nextPage()", async () => {
    const { paymesh } = client([list(["a"], true, "a"), list(["b"], false, null)]);
    const first = await paymesh.customers.list({ limit: 1 });
    expect(first.hasNextPage()).toBe(true);
    const second = await first.nextPage();
    expect(second?.data.map((c) => c.id)).toEqual(["b"]);
    expect(second?.hasNextPage()).toBe(false);
    expect(await second?.nextPage()).toBeNull();
  });

  it("is lazy: no request until awaited or iterated", async () => {
    const { paymesh, calls } = client([list([], false, null)]);
    const pending = paymesh.payments.list();
    expect(calls).toHaveLength(0);
    await pending;
    expect(calls).toHaveLength(1);
  });

  it("propagates errors during iteration", async () => {
    const { paymesh } = client([list(["a"], true, "a"), { status: 400, body: { error: { type: "invalid_request_error", code: "invalid_request" } } }]);
    const seen: string[] = [];
    await expect(
      (async () => {
        for await (const p of paymesh.payments.list()) seen.push(p.id);
      })(),
    ).rejects.toMatchObject({ code: "invalid_request" });
    expect(seen).toEqual(["a"]);
  });

  it("paginates nested and admin lists", async () => {
    const { paymesh, calls } = client([list(["pmt_1"], true, "pmt_1"), list(["pmt_2"], false, null)]);
    const tokens = await paymesh.customers.listPaymentMethods("cus_1").toArray();
    expect(tokens).toHaveLength(2);
    expect(calls[0]!.url.pathname).toBe("/v1/customers/cus_1/payment_methods");

    const d = client([list(["whd_1"], false, null)]);
    await d.paymesh.admin.webhookEndpoints.deliveries("we_1").toArray();
    expect(d.calls[0]!.url.pathname).toBe("/v1/admin/webhook_endpoints/we_1/deliveries");

    const r = client([list(["ri_1"], false, null)]);
    await r.paymesh.admin.reconciliation.listItems("rr_1", { outcome: "amount_mismatch" }).toArray();
    expect(r.calls[0]!.url.pathname).toBe("/v1/admin/reconciliation/runs/rr_1/items");
    expect(r.calls[0]!.url.searchParams.get("outcome")).toBe("amount_mismatch");
  });
});
