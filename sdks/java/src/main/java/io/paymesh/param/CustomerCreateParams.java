package io.paymesh.param;

import java.util.Map;

/** Parameters for creating or updating a customer (spec 04 §4.6). */
public final class CustomerCreateParams extends ApiParams {
  private CustomerCreateParams(Map<String, Object> values) {
    super(values);
  }

  public static Builder builder() {
    return new Builder();
  }

  /** Builder. */
  public static final class Builder extends ApiParams.Builder<Builder> {
    public Builder name(String v) { return set("name", v); }
    public Builder email(String v) { return set("email", v); }
    public Builder phone(String v) { return set("phone", v); }
    public Builder taxId(String v) { return set("tax_id", v); }
    /** Address for invoices (line1, line2, city, state, postal_code, country); an empty map removes it. */
    public Builder address(Map<String, String> v) { return set("address", v == null ? null : new java.util.LinkedHashMap<>(v)); }
    public Builder reference(String v) { return set("reference", v); }

    public CustomerCreateParams build() {
      return new CustomerCreateParams(values);
    }
  }
}
