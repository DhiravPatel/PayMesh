package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/** Kind of an MRR movement. Values added by newer API versions deserialise to {@link #UNKNOWN}. */
public enum MrrMovementKind {
  NEW("new"),
  EXPANSION("expansion"),
  CONTRACTION("contraction"),
  /** The subscription was cancelled, completed, became unpaid or was paused. */
  CHURN("churn"),
  /** The subscription counts again after a churn. */
  REACTIVATION("reactivation"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  MrrMovementKind(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "churn"}; pass it as the {@code kind} filter of {@code listMrrMovements}. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static MrrMovementKind fromValue(String value) {
    for (MrrMovementKind v : values()) {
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
