package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/** Who sets the amount of a payment link. Values added by newer API versions deserialise to {@link #UNKNOWN}. */
public enum PaymentLinkAmountType {
  /** The customer pays {@code amount}. */
  FIXED("fixed"),
  /** The customer chooses the amount, within {@code min_amount} and {@code max_amount}; {@code amount} is the suggestion. */
  CUSTOMER_CHOICE("customer_choice"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  PaymentLinkAmountType(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "customer_choice"}; pass it as {@code amount_type} when creating a link. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static PaymentLinkAmountType fromValue(String value) {
    for (PaymentLinkAmountType v : values()) {
      if (v != UNKNOWN && v.value.equals(value)) {
        return v;
      }
    }
    return UNKNOWN;
  }

  @Override
  public String toString() {
    return value;
  }
}
