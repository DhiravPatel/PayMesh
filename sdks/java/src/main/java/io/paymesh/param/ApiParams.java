package io.paymesh.param;

import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.Map;

/**
 * Base of typed request parameters. Builders write into an ordered map that is serialised as the
 * JSON body; {@code putExtra} allows fields newer than this SDK.
 */
public abstract class ApiParams {
  private final Map<String, Object> values;

  protected ApiParams(Map<String, Object> values) {
    this.values = Collections.unmodifiableMap(new LinkedHashMap<>(values));
  }

  /** JSON body as a map (snake_case keys). */
  public Map<String, Object> toMap() {
    return values;
  }

  /** Shared builder plumbing. */
  @SuppressWarnings("unchecked")
  protected abstract static class Builder<B extends Builder<B>> {
    protected final Map<String, Object> values = new LinkedHashMap<>();

    protected B set(String key, Object value) {
      if (value == null) {
        values.remove(key);
      } else {
        values.put(key, value);
      }
      return (B) this;
    }

    /** Sets a field this SDK version does not model yet. */
    public B putExtra(String key, Object value) {
      return set(key, value);
    }

    /** Merchant metadata (≤ 50 keys, string values ≤ 500 chars). */
    public B metadata(Map<String, String> metadata) {
      return set("metadata", metadata == null ? null : new LinkedHashMap<>(metadata));
    }

    protected void require(String... keys) {
      for (String k : keys) {
        if (!values.containsKey(k)) {
          throw new IllegalArgumentException(k + " is required");
        }
      }
    }
  }
}
