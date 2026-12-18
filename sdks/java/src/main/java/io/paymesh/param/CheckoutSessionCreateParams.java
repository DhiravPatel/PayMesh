package io.paymesh.param;

import io.paymesh.model.TransferPlanItem;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;

/** Parameters for {@code POST /v1/checkout/sessions} (spec 04 §4.4). */
public final class CheckoutSessionCreateParams extends ApiParams {
  private CheckoutSessionCreateParams(Map<String, Object> values) {
    super(values);
  }

  public static Builder builder() {
    return new Builder();
  }

  /** Builder; amount, currency and orderId are required. */
  public static final class Builder extends ApiParams.Builder<Builder> {
    public Builder amount(Long amount) { return set("amount", amount); }
    public Builder currency(String currency) { return set("currency", currency); }
    public Builder orderId(String orderId) { return set("order_id", orderId); }
    public Builder allowedMethods(List<String> v) { return set("allowed_methods", v); }
    public Builder methodOrder(List<String> v) { return set("method_order", v); }
    public Builder customer(Map<String, Object> v) { return set("customer", v); }
    public Builder returnUrl(String v) { return set("return_url", v); }
    /** {@code {"mode": "hosted"|"embedded", "locale": "en-IN", "theme": {...}}}. */
    public Builder ui(Map<String, Object> v) { return set("ui", v); }
    public Builder expiresIn(Integer seconds) { return set("expires_in", seconds); }
    /** A split plan (1 to 10 items) for the session's payment. */
    public Builder transfers(List<TransferPlanItem> v) { return set("transfers", v == null ? null : new ArrayList<>(v)); }

    public CheckoutSessionCreateParams build() {
      require("amount", "currency", "order_id");
      return new CheckoutSessionCreateParams(values);
    }
  }
}
