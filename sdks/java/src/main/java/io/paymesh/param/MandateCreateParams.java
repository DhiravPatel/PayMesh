package io.paymesh.param;

import io.paymesh.model.PaymentMethod;
import java.util.Collections;
import java.util.Map;

/** Parameters for {@code POST /v1/mandates} (spec 04 §4.8). */
public final class MandateCreateParams extends ApiParams {
  private MandateCreateParams(Map<String, Object> values) {
    super(values);
  }

  public static Builder builder() {
    return new Builder();
  }

  /** Builder; customerId, method, currency and frequency are required. */
  public static final class Builder extends ApiParams.Builder<Builder> {
    public Builder customerId(String v) { return set("customer_id", v); }
    public Builder method(PaymentMethod v) { return set("method", v); }
    /** max or fixed. */
    public Builder amountRule(String v) { return set("amount_rule", v); }
    public Builder maxAmount(Long v) { return set("max_amount", v); }
    public Builder currency(String v) { return set("currency", v); }
    /** monthly, weekly, daily, yearly, as_presented. */
    public Builder frequency(String v) { return set("frequency", v); }
    public Builder startAt(String rfc3339) { return set("start_at", rfc3339); }
    public Builder endAt(String rfc3339) { return set("end_at", rfc3339); }
    public Builder firstPaymentAmount(Long amount) {
      return set("first_payment", amount == null ? null : Collections.singletonMap("amount", amount));
    }
    /** Until when the customer can approve: at most 30 days ahead, default 7 days. */
    public Builder approveBy(String rfc3339) { return set("approve_by", rfc3339); }
    public Builder returnUrl(String v) { return set("return_url", v); }

    public MandateCreateParams build() {
      require("customer_id", "method", "currency", "frequency");
      return new MandateCreateParams(values);
    }
  }
}
