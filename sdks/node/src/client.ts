import { ApiClient, type PayMeshOptions } from "./core.js";
import { Admin } from "./resources/admin.js";
import { Batches, Checkout, Coupons, CustomerPortal, Customers, Disputes, Events, Invoices, Mandates, PaymentLinks, PaymentPageOrders, PaymentPages, Plans, QRCodes, Refunds, Subscriptions, TransferRecipients, Transfers, VirtualAccounts } from "./resources/merchant.js";
import { Payments } from "./resources/payments.js";
import { Webhooks } from "./webhooks.js";

/**
 * PayMesh API client.
 *
 * ```ts
 * import PayMesh from "@paymesh/node";
 * const paymesh = new PayMesh(process.env.PAYMESH_SECRET_KEY!, { baseUrl: "http://localhost:8080" });
 * const payment = await paymesh.payments.create({ amount: 250000, currency: "INR", order_id: "order_1" });
 * ```
 */
export class PayMesh extends ApiClient {
  readonly payments: Payments;
  readonly checkout: Checkout;
  readonly refunds: Refunds;
  readonly customers: Customers;
  readonly customerPortal: CustomerPortal;
  readonly paymentLinks: PaymentLinks;
  readonly paymentPages: PaymentPages;
  readonly paymentPageOrders: PaymentPageOrders;
  /** Many payment links or refunds at once. */
  readonly batches: Batches;
  /** UPI QR codes customers scan to pay. */
  readonly qrCodes: QRCodes;
  /** Bank account numbers (with IFSC) and UPI IDs customers pay into. */
  readonly virtualAccounts: VirtualAccounts;
  /** Accounts at the provider that payments can be transferred to. */
  readonly transferRecipients: TransferRecipients;
  /** Parts of captured payments sent on to recipients (split payments). */
  readonly transfers: Transfers;
  readonly mandates: Mandates;
  readonly plans: Plans;
  readonly coupons: Coupons;
  readonly subscriptions: Subscriptions;
  readonly invoices: Invoices;
  readonly disputes: Disputes;
  readonly events: Events;
  readonly admin: Admin;
  /** Webhook signature verification (no API key needed). */
  readonly webhooks: Webhooks;

  /** Also available without a client: `PayMesh.webhooks.constructEvent(...)`. */
  static readonly webhooks = new Webhooks();

  constructor(apiKey: string, options: PayMeshOptions = {}) {
    super(apiKey, options);
    this.payments = new Payments(this);
    this.checkout = new Checkout(this);
    this.refunds = new Refunds(this);
    this.customers = new Customers(this);
    this.customerPortal = new CustomerPortal(this);
    this.paymentLinks = new PaymentLinks(this);
    this.paymentPages = new PaymentPages(this);
    this.paymentPageOrders = new PaymentPageOrders(this);
    this.batches = new Batches(this);
    this.qrCodes = new QRCodes(this);
    this.virtualAccounts = new VirtualAccounts(this);
    this.transferRecipients = new TransferRecipients(this);
    this.transfers = new Transfers(this);
    this.mandates = new Mandates(this);
    this.plans = new Plans(this);
    this.coupons = new Coupons(this);
    this.subscriptions = new Subscriptions(this);
    this.invoices = new Invoices(this);
    this.disputes = new Disputes(this);
    this.events = new Events(this);
    this.admin = new Admin(this);
    this.webhooks = PayMesh.webhooks;
  }
}
