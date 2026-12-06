package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/** Payment status (spec 03). Values added by newer API versions deserialise to {@link #UNKNOWN}. */
public enum PaymentStatus {
  CREATED("created"),
  REQUIRES_REVIEW("requires_review"),
  REQUIRES_CUSTOMER_ACTION("requires_customer_action"),
  PROCESSING("processing"),
  AUTHORIZED("authorized"),
  SUCCEEDED("succeeded"),
  FAILED("failed"),
  CANCELLED("cancelled"),
  EXPIRED("expired"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  PaymentStatus(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "created"}. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static PaymentStatus fromValue(String value) {
    for (PaymentStatus v : values()) {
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
