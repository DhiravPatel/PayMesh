package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/** next_action type (spec 03 §3.8). Values added by newer API versions deserialise to {@link #UNKNOWN}. */
public enum NextActionType {
  REDIRECT("redirect"),
  UPI_INTENT("upi_intent"),
  UPI_QR("upi_qr"),
  UPI_COLLECT_PENDING("upi_collect_pending"),
  SDK_HANDOFF("sdk_handoff"),
  DISPLAY_BANK_TRANSFER("display_bank_transfer"),
  AWAIT_OTP("await_otp"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  NextActionType(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "redirect"}. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static NextActionType fromValue(String value) {
    for (NextActionType v : values()) {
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
