package io.paymesh.param;

import java.util.Map;

/** Parameters for {@code POST /v1/refunds} (spec 04 §4.5.1). */
public final class RefundCreateParams extends ApiParams {
  private RefundCreateParams(Map<String, Object> values) {
    super(values);
  }

  public static Builder builder() {
    return new Builder();
  }

  /** Builder; paymentId is required for {@code refunds().create}. */
  public static final class Builder extends ApiParams.Builder<Builder> {
    public Builder paymentId(String v) { return set("payment_id", v); }
    /** Refund this duplicate charge instead of the payment itself. */
    public Builder providerPaymentId(String v) { return set("provider_payment_id", v); }
    /** Default: remaining refundable amount. */
    public Builder amount(Long v) { return set("amount", v); }
    /** requested_by_customer, duplicate, fraudulent, order_cancelled, other. */
    public Builder reason(String v) { return set("reason", v); }
    /** normal or instant. */
    public Builder speed(String v) { return set("speed", v); }
    public Builder refundReference(String v) { return set("refund_reference", v); }
    /**
     * Take the payment's transfers back in proportion to this refund once it has succeeded (all that is left of them when the
     * payment is refunded in full). Needs {@code payments:write} as well as {@code refunds:write}; follow it with
     * {@code refunds().transferReversal(id)}.
     */
    public Builder reverseTransfers(boolean v) { return set("reverse_transfers", v); }

    public RefundCreateParams build() {
      return new RefundCreateParams(values);
    }
  }
}
