package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/** Checkout session status. Values added by newer API versions deserialise to {@link #UNKNOWN}. */
public enum CheckoutSessionStatus {
  OPEN("open"),
  COMPLETE("complete"),
  EXPIRED("expired"),
  CANCELLED("cancelled"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  CheckoutSessionStatus(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "open"}. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static CheckoutSessionStatus fromValue(String value) {
    for (CheckoutSessionStatus v : values()) {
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
