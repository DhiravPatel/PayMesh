package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/** Refund status. Values added by newer API versions deserialise to {@link #UNKNOWN}. */
public enum RefundStatus {
  CREATED("created"),
  PENDING("pending"),
  PROCESSING("processing"),
  SUCCEEDED("succeeded"),
  FAILED("failed"),
  CANCELLED("cancelled"),
  REVERSED("reversed"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  RefundStatus(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "created"}. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static RefundStatus fromValue(String value) {
    for (RefundStatus v : values()) {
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
