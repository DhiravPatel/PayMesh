package io.paymesh.param;

import io.paymesh.model.PaymentMethod;
import io.paymesh.model.TransferPlanItem;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;

/** Parameters for {@code POST /v1/payments} (spec 04 §4.3.1). */
public final class PaymentCreateParams extends ApiParams {
  private PaymentCreateParams(Map<String, Object> values) {
    super(values);
  }

  public static Builder builder() {
    return new Builder();
  }

  /** Builder; amount, currency and orderId are required. */
  public static final class Builder extends ApiParams.Builder<Builder> {
    /** Minor units (250000 INR = ₹2,500.00). */
    public Builder amount(Long amount) { return set("amount", amount); }
    public Builder currency(String currency) { return set("currency", currency); }
    public Builder orderId(String orderId) { return set("order_id", orderId); }
    public Builder paymentMethod(PaymentMethod pm) { return set("payment_method", pm); }
    /** Shorthand such as {@code "upi"}. */
    public Builder paymentMethod(String type) { return set("payment_method", type); }
    /** {@code automatic} (default) or {@code manual}. */
    public Builder captureMethod(String v) { return set("capture_method", v); }
    /** {@code {"id": "cus_..."}} or {@code {name, email, phone, reference}}. */
    public Builder customer(Map<String, Object> customer) { return set("customer", customer); }
    public Builder customerId(String id) { return set("customer", java.util.Collections.singletonMap("id", id)); }
    public Builder description(String v) { return set("description", v); }
    public Builder returnUrl(String v) { return set("return_url", v); }
    public Builder cancelUrl(String v) { return set("cancel_url", v); }
    /** false: create without contacting a provider (confirm later). */
    public Builder confirm(Boolean v) { return set("confirm", v); }
    /** {@code {"connection_id": ...}}, {@code {"policy_id": ...}} or {@code {"exclude": [...]}}. */
    public Builder routing(Map<String, Object> v) { return set("routing", v); }
    public Builder expiresIn(Integer seconds) { return set("expires_in", seconds); }
    public Builder statementDescriptor(String v) { return set("statement_descriptor", v); }
    public Builder billingAddress(Map<String, Object> v) { return set("billing_address", v); }
    public Builder shippingAddress(Map<String, Object> v) { return set("shipping_address", v); }
    public Builder browserInfo(Map<String, Object> v) { return set("browser_info", v); }
    public Builder mandate(Map<String, Object> v) { return set("mandate", v); }
    /** {@code on_session} or {@code off_session}. */
    public Builder setupFutureUsage(String v) { return set("setup_future_usage", v); }
    /** Charges a saved method while the customer is not there. */
    public Builder offSession(boolean v) { return set("off_session", v); }
    /**
     * A split plan (1 to 10 items): PayMesh makes these transfers once the payment is captured. The payment is then
     * captured at the recipients' connection.
     */
    public Builder transfers(List<TransferPlanItem> v) { return set("transfers", v == null ? null : new ArrayList<>(v)); }

    public PaymentCreateParams build() {
      require("amount", "currency", "order_id");
      return new PaymentCreateParams(values);
    }
  }
}
