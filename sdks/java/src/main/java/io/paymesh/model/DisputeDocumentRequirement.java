package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonCreator;
import com.fasterxml.jackson.annotation.JsonValue;

/**
 * How a defence reason needs a document type: {@code required} and {@code optional} take one file,
 * {@code one_or_more} several. Values added by newer API versions deserialise to {@link #UNKNOWN}.
 */
public enum DisputeDocumentRequirement {
  REQUIRED("required"),
  ONE_OR_MORE("one_or_more"),
  OPTIONAL("optional"),
  ALTERNATIVE("alternative"),
  /** A value this SDK version does not know yet. */
  UNKNOWN("unknown");

  private final String value;

  DisputeDocumentRequirement(String value) {
    this.value = value;
  }

  /** Wire value, e.g. {@code "one_or_more"}. */
  @JsonValue
  public String getValue() {
    return value;
  }

  @JsonCreator
  public static DisputeDocumentRequirement fromValue(String value) {
    for (DisputeDocumentRequirement v : values()) {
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
