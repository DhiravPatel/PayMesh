package io.paymesh.param;

import java.util.Map;

/** Parameters for {@code POST /v1/customer_portal/sessions}. */
public final class CustomerPortalSessionCreateParams extends ApiParams {
  private CustomerPortalSessionCreateParams(Map<String, Object> values) {
    super(values);
  }

  public static Builder builder() {
    return new Builder();
  }

  /** Builder; customer is required. */
  public static final class Builder extends ApiParams.Builder<Builder> {
    /** The {@code cus_} ID. */
    public Builder customer(String customerId) { return set("customer", customerId); }
    /** Where the page's "Return" button leads; https, on one of the account's return URL domains when that list is set. */
    public Builder returnUrl(String v) { return set("return_url", v); }
    /** Seconds the link works: 300 to 86400 (default 3600). */
    public Builder expiresIn(Integer seconds) { return set("expires_in", seconds); }
    /**
     * Let the customer change their name, e-mail, phone, tax number and billing address on the page (off by default);
     * each change sends a {@code customer.updated} event with {@code via: customer_portal}.
     */
    public Builder allowDetailsUpdate(Boolean v) { return set("allow_details_update", v); }

    public CustomerPortalSessionCreateParams build() {
      require("customer");
      return new CustomerPortalSessionCreateParams(values);
    }
  }
}
