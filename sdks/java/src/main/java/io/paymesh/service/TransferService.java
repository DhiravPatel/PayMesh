package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Transfer;
import io.paymesh.model.TransferEntry;
import io.paymesh.model.TransferPlan;
import io.paymesh.model.TransferReversal;
import io.paymesh.model.TransferTotal;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/**
 * Transfers ({@code /v1/transfers}): parts of a captured payment sent on to recipient accounts of the connection that captured
 * it (split payments; Razorpay Route).
 */
public final class TransferService extends BaseService {
  public TransferService(ApiRequestor requestor) {
    super(requestor);
  }

  /**
   * Transfers a captured payment to recipients, up to 10 at once: {@code {transfers: [{recipient_id, amount, on_hold, hold_until,
   * description, metadata}, ...]}} ({@code recipient_id} and {@code amount} required; {@code hold_until} needs {@code on_hold}).
   * Returns the transfers made, each {@code pending} or {@code processed}, {@code failed} if the provider refused it, or {@code
   * creating} when the provider did not answer (PayMesh then looks for it and never sends it again).
   */
  public PagedList<Transfer> create(String paymentId, Map<String, Object> params) {
    return create(paymentId, params, RequestOptions.NONE);
  }

  public PagedList<Transfer> create(String paymentId, Map<String, Object> params, RequestOptions opts) {
    return requestList("POST", path("/v1/payments/%s/transfers", paymentId), params, opts, Transfer.class);
  }

  public Transfer retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public Transfer retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/transfers/%s", id), null, opts, Transfer.class);
  }

  /**
   * Newest first. Filters: {@code payment_id}, {@code recipient_id} and {@code status} (creating, pending, processed, failed,
   * reversed, partially_reversed). {@code params} may be null.
   */
  public PagedList<Transfer> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Transfer> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/transfers", params, opts, Transfer.class);
  }

  /**
   * Takes money back from the recipient: {@code {amount}}, by default (null {@code params}) all that is left. Only a {@code
   * processed} or {@code partially_reversed} transfer. The reversal is {@code succeeded}, {@code failed} (e.g. the recipient's
   * balance is too low) or {@code creating} when the provider did not answer.
   */
  public TransferReversal reverse(String id, Map<String, Object> params) {
    return reverse(id, params, RequestOptions.NONE);
  }

  public TransferReversal reverse(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/transfers/%s/reversals", id), params, opts, TransferReversal.class);
  }

  /** The reversals of a transfer, oldest first, all in one answer. */
  public PagedList<TransferReversal> listReversals(String id) {
    return listReversals(id, RequestOptions.NONE);
  }

  public PagedList<TransferReversal> listReversals(String id, RequestOptions opts) {
    return requestList("GET", path("/v1/transfers/%s/reversals", id), null, opts, TransferReversal.class);
  }

  /**
   * The recipient's provider holds the money until you release it, or until {@code hold_until} ({@code {hold_until}}, at most a
   * year ahead; {@code params} may be null).
   */
  public Transfer hold(String id, Map<String, Object> params) {
    return hold(id, params, RequestOptions.NONE);
  }

  public Transfer hold(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/transfers/%s/hold", id), params, opts, Transfer.class);
  }

  /** Releases a held transfer; the provider's settlement schedule still applies after the release. */
  public Transfer release(String id) {
    return release(id, RequestOptions.NONE);
  }

  public Transfer release(String id, RequestOptions opts) {
    return request("POST", path("/v1/transfers/%s/release", id), null, opts, Transfer.class);
  }

  /**
   * The split plan a payment was created with (directly, or through its checkout session or payment link) and what became of
   * it: {@code pending}, {@code done} ({@code transfer_ids}), {@code failed} ({@code failure_message}) or {@code skipped}.
   */
  public TransferPlan retrievePlan(String paymentId) {
    return retrievePlan(paymentId, RequestOptions.NONE);
  }

  public TransferPlan retrievePlan(String paymentId, RequestOptions opts) {
    return request("GET", path("/v1/payments/%s/transfer_plan", paymentId), null, opts, TransferPlan.class);
  }

  /**
   * What reached recipients and what was taken back, newest first: the lines of their statements. Filters: {@code from}
   * (included), {@code to} (not included), {@code recipient_id}, {@code transfer_id} and {@code currency}. {@code params} may be
   * null. The entries of a period that is over do not change.
   */
  public PagedList<TransferEntry> listEntries(Map<String, Object> params) {
    return listEntries(params, RequestOptions.NONE);
  }

  public PagedList<TransferEntry> listEntries(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/transfer_entries", params, opts, TransferEntry.class);
  }

  /**
   * What each recipient received in a period, a row per currency: {@code from} (included) and {@code to} (not included) are
   * required, at most 366 days apart. With {@code group_by} {@code currency}, what all of them did. Filters: {@code
   * recipient_id} and {@code currency}.
   */
  public PagedList<TransferTotal> listTotals(Map<String, Object> params) {
    return listTotals(params, RequestOptions.NONE);
  }

  public PagedList<TransferTotal> listTotals(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/transfer_totals", params, opts, TransferTotal.class);
  }
}
