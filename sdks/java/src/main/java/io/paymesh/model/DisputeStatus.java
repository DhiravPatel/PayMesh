package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/** Dispute status. Values added by newer API versions deserialise to {@link #UNKNOWN}. */
public enum DisputeStatus {
  OPEN("open"),
  NEEDS_RESPONSE("needs_response"),
  UNDER_REVIEW("under_review"),
  WON("won"),
  LOST("lost"),
  ACCEPTED("accepted"),
  CLOSED("closed"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  DisputeStatus(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "open"}. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static DisputeStatus fromValue(String value) {
    for (DisputeStatus v : values()) {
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
