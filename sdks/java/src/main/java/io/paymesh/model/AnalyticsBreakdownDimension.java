package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/**
 * What a breakdown splits payments by. The method details (card network and type, issuer country,
 * UPI app, bank, wallet) are those the provider reported. Values added by newer API versions
 * deserialise to {@link #UNKNOWN}.
 */
public enum AnalyticsBreakdownDimension {
  METHOD("method"),
  PROVIDER("provider"),
  CONNECTION("connection"),
  /**
   * {@code subscription}, {@code mandate}, {@code payment_link}, {@code payment_page}, {@code checkout}, {@code saved_method}
   * or {@code api}.
   */
  SOURCE("source"),
  CHANNEL("channel"),
  CARD_NETWORK("card_network"),
  CARD_TYPE("card_type"),
  CARD_COUNTRY("card_country"),
  UPI_APP("upi_app"),
  BANK("bank"),
  WALLET("wallet"),
  /** Failed payments only. */
  FAILURE_CODE("failure_code"),
  /** Failed payments only. */
  FAILURE_CATEGORY("failure_category"),
  /** Local hour 0–23; every key is returned, in order. */
  HOUR_OF_DAY("hour_of_day"),
  /** 1 Monday – 7 Sunday; every key is returned, in order. */
  DAY_OF_WEEK("day_of_week"),
  /** {@code <day>-<hour>}; every key is returned, in order. */
  WEEKDAY_HOUR("weekday_hour"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  AnalyticsBreakdownDimension(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "card_network"}; pass it as the {@code dimension} param of {@code breakdown}. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static AnalyticsBreakdownDimension fromValue(String value) {
    for (AnalyticsBreakdownDimension v : values()) {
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
