package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/** UPI flow. Values added by newer API versions deserialise to {@link #UNKNOWN}. */
public enum UpiFlow {
  INTENT("intent"),
  QR("qr"),
  COLLECT("collect"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  UpiFlow(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "intent"}. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static UpiFlow fromValue(String value) {
    for (UpiFlow v : values()) {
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
