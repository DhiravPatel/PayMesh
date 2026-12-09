import { Link, useSearchParams } from "react-router-dom";
import { invoices } from "../../api/endpoints";
import type { InvoiceFilters } from "../../api/endpoints";
import { useCursorList } from "../../api/pagination";
import type { Invoice } from "../../api/types";
import { Button } from "../../components/Button";
import { SelectField, TextField } from "../../components/Field";
import { Callout, Money, PageHeader } from "../../components/Misc";
import { EmptyState, Pagination, QueryState } from "../../components/States";
import { Table } from "../../components/Table";
import { formatDateTime } from "../../lib/format";
import { formatDay } from "../../lib/invoices";
import { useDays } from "../../lib/queries";
import { InvoiceStatusBadge, kindLabel } from "./parts";

const KEYS = ["kind", "status", "from", "to", "payment_id"] as const;

export default function InvoicesList() {
  const [params, setParams] = useSearchParams();
  const days = useDays();
  const f = Object.fromEntries(
    KEYS.map((key) => [key, params.get(key) ?? ""]),
  ) as Record<(typeof KEYS)[number], string>;
  const set =
    (key: (typeof KEYS)[number]) => (e: { target: { value: string } }) => {
      const next = new URLSearchParams(params);
      if (e.target.value) next.set(key, e.target.value);
      else next.delete(key);
      setParams(next, { replace: true });
    };
  // A payment ID, or the number of an invoice or credit note.
  const search = f.payment_id.trim();
  const paymentId = search.startsWith("pay_") ? search : "";
  const filters: InvoiceFilters = {
    kind: f.kind || undefined,
    status: f.status || undefined,
    payment_id: paymentId || undefined,
    number: search && !paymentId ? search : undefined,
    "created[gte]": f.from ? days.start(f.from) : undefined,
    "created[lt]": f.to ? days.end(f.to) : undefined,
  };
  const active = KEYS.some((key) => f[key]);
  const list = useCursorList<Invoice>(
    ["invoices", "list", filters],
    (c) => invoices.list({ ...filters, ...c }),
    {
      enabled: days.ready || !(f.from || f.to),
    },
  );

  return (
    <>
      <PageHeader
        title="Invoices"
        subtitle="Tax invoices for payments, and credit notes for money returned. Prices include tax."
      />
      <div
        className="filters__form filters__form--inline"
        role="search"
        aria-label="Invoice filters"
      >
        <SelectField
          label="Kind"
          value={f.kind}
          onChange={set("kind")}
          placeholder="Invoices and credit notes"
          options={[
            { value: "invoice", label: "Invoices" },
            { value: "credit_note", label: "Credit notes" },
          ]}
        />
        <SelectField
          label="Status"
          value={f.status}
          onChange={set("status")}
          placeholder="Any status"
          options={[
            { value: "issued", label: "Issued" },
            { value: "draft", label: "Drafts" },
          ]}
        />
        <TextField
          label="Created from"
          hint={days.hint}
          type="date"
          value={f.from}
          onChange={set("from")}
        />
        <TextField
          label="Created to (inclusive)"
          hint={days.hint}
          type="date"
          value={f.to}
          onChange={set("to")}
        />
        <TextField
          label="Payment ID or number"
          placeholder="pay_… or INV-2627-00012"
          value={f.payment_id}
          onChange={set("payment_id")}
        />
        {active && (
          <Button
            onClick={() => setParams(new URLSearchParams(), { replace: true })}
          >
            Clear
          </Button>
        )}
      </div>
      {f.status === "draft" && (
        <Callout tone="info">
          Drafts wait for details the tax needs, most often the customer’s
          state. The customer can complete a draft from the invoice link, or you
          can complete it on the invoice or payment page. A draft gets its
          number when it is issued.
        </Callout>
      )}
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          <EmptyState
            title={
              active ? "No invoices match these filters" : "No invoices yet"
            }
          >
            {active
              ? "Try widening the filters."
              : "Set up invoicing in Settings. Then invoices are made for succeeded payments, automatically or from the payment page."}
          </EmptyState>
        }
      >
        <Table
          caption="Invoices"
          captionHidden
          rows={list.items}
          rowKey={(i) => i.id}
          columns={[
            {
              header: "Number",
              cell: (i) => (
                <Link to={`/invoices/${i.id}`} className="mono">
                  {i.number || i.id}
                </Link>
              ),
            },
            { header: "Kind", cell: (i) => kindLabel(i.kind) },
            {
              header: "Status",
              cell: (i) => <InvoiceStatusBadge status={i.status} />,
            },
            {
              header: "Amount",
              align: "right",
              cell: (i) => <Money amount={i.amount} currency={i.currency} />,
            },
            {
              header: "Tax",
              align: "right",
              cell: (i) =>
                i.status === "issued" ? (
                  <Money amount={i.tax_amount} currency={i.currency} />
                ) : (
                  "—"
                ),
              priority: "low",
            },
            {
              header: "Payment",
              cell: (i) => (
                <Link to={`/payments/${i.payment_id}`} className="mono">
                  {i.payment_id}
                </Link>
              ),
              priority: "low",
            },
            { header: "Issued", cell: (i) => formatDay(i.issue_date) },
            {
              header: "Created",
              cell: (i) => formatDateTime(i.created_at),
              priority: "low",
            },
          ]}
        />
        <Pagination
          page={list.page}
          hasPrev={list.hasPrev}
          hasNext={list.hasNext}
          onPrev={list.prev}
          onNext={list.next}
          isFetching={list.isFetching}
        />
      </QueryState>
    </>
  );
}
