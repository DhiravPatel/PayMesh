package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/** Mandate status. Values added by newer API versions deserialise to {@link #UNKNOWN}. */
public enum MandateStatus {
  CREATED("created"),
  REQUIRES_ACTION("requires_action"),
  PENDING("pending"),
  ACTIVE("active"),
  PAUSED("paused"),
  REVOKED("revoked"),
  EXPIRED("expired"),
  FAILED("failed"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  MandateStatus(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "created"}. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static MandateStatus fromValue(String value) {
    for (MandateStatus v : values()) {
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
