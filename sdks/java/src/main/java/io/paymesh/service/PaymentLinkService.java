package io.paymesh.service;

import com.fasterxml.jackson.databind.node.NullNode;
import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.PaymentLink;
import io.paymesh.net.ApiRequestor;
import java.util.Arrays;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/** Payment links (spec 04 §4.7). */
public final class PaymentLinkService extends BaseService {
  public PaymentLinkService(ApiRequestor requestor) {
    super(requestor);
  }

  /** Fields a {@code null} value clears in {@link #update}. */
  private static final List<String> CLEARABLE =
      Arrays.asList("expires_at", "max_uses", "customer_notify", "reference", "min_partial_amount", "reminder_days",
          "min_amount", "max_amount", "presets", "transfers");

  /**
   * {@code {amount, currency, description, expires_at, max_uses, customer_notify, allowed_methods, return_url, metadata,
   * reference, accept_partial, min_partial_amount, reminder_days, remind_before_expiry, amount_type, min_amount, max_amount,
   * presets, transfers}}. With {@code accept_partial} the customer pays in parts until {@code amount} is paid (not with
   * {@code max_uses}). {@code reminder_days} (up to 3 days after creation, 1 to 60) and {@code remind_before_expiry} need
   * {@code customer_notify.email}; only live links are e-mailed. With {@code amount_type} {@code customer_choice}
   * ({@link io.paymesh.model.PaymentLinkAmountType#getValue()}) the customer chooses the amount: {@code amount} is the
   * suggestion and lies within the optional {@code min_amount} and {@code max_amount}, as do the up to four
   * {@code presets}; not with {@code accept_partial}. {@code transfers} is a split plan (a list of
   * {@link io.paymesh.model.TransferPlanItem}, or of maps with {@code recipient_id}, {@code amount} or {@code percent},
   * {@code on_hold}, {@code hold_days}, {@code description}) passed to every payment made with the link; links whose amount
   * varies take percentages only.
   */
  public PaymentLink create(Map<String, Object> params) {
    return create(params, RequestOptions.NONE);
  }

  public PaymentLink create(Map<String, Object> params, RequestOptions opts) {
    return request("POST", "/v1/payment_links", params, opts, PaymentLink.class);
  }

  public PaymentLink retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public PaymentLink retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/payment_links/%s", id), null, opts, PaymentLink.class);
  }

  /**
   * Changes a link that is not {@code completed} (else 409): {@code description, expires_at, max_uses, metadata,
   * customer_notify, reference, min_partial_amount, reminder_days, remind_before_expiry, min_amount, max_amount, presets,
   * transfers}.
   * Absent keys are kept; a key mapped to {@code null} clears {@code expires_at, max_uses, customer_notify, reference,
   * min_partial_amount, reminder_days, min_amount, max_amount} or {@code presets}, or ends the split plan
   * ({@code transfers}). The amount, currency, methods and return URL never change.
   */
  public PaymentLink update(String id, Map<String, Object> params) {
    return update(id, params, RequestOptions.NONE);
  }

  public PaymentLink update(String id, Map<String, Object> params, RequestOptions opts) {
    if (params != null) {
      Map<String, Object> body = null;
      for (String key : CLEARABLE) {
        if (params.containsKey(key) && params.get(key) == null) {
          if (body == null) {
            body = new LinkedHashMap<>(params);
          }
          body.put(key, NullNode.getInstance()); // null values are left out
        }
      }
      if (body != null) {
        params = body;
      }
    }
    return request("PATCH", path("/v1/payment_links/%s", id), params, opts, PaymentLink.class);
  }

  /**
   * Filters: {@code status} (active, inactive, expired, completed), {@code reference}, {@code accept_partial} and
   * {@code created} ({@code {gte=..., lt=...}}).
   */
  public PagedList<PaymentLink> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<PaymentLink> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/payment_links", params, opts, PaymentLink.class);
  }

  public PaymentLink deactivate(String id) {
    return deactivate(id, RequestOptions.NONE);
  }

  public PaymentLink deactivate(String id, RequestOptions opts) {
    return request("POST", path("/v1/payment_links/%s/deactivate", id), null, opts, PaymentLink.class);
  }

  /** Lets a deactivated link take payments again; 409 when it has expired or completed meanwhile. */
  public PaymentLink activate(String id) {
    return activate(id, RequestOptions.NONE);
  }

  public PaymentLink activate(String id, RequestOptions opts) {
    return request("POST", path("/v1/payment_links/%s/activate", id), null, opts, PaymentLink.class);
  }

  /** E-mails an active live link to its {@code customer_notify.email} again (at most once an hour). */
  public PaymentLink send(String id) {
    return send(id, RequestOptions.NONE);
  }

  public PaymentLink send(String id, RequestOptions opts) {
    return request("POST", path("/v1/payment_links/%s/send", id), null, opts, PaymentLink.class);
  }
}
