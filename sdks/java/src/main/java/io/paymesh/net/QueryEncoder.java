package io.paymesh.net;

import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collection;
import java.util.List;
import java.util.Map;

/**
 * Query-string encoding used by PayMesh: lists become repeated {@code key[]=v}
 * ({@code expand[]=attempts}), maps become {@code key[sub]=v} ({@code created[gte]=...}),
 * nulls are skipped. Brackets are percent-encoded ({@code expand%5B%5D=attempts}) because
 * {@link java.net.URI} rejects literal brackets in queries; servers decode them identically.
 */
public final class QueryEncoder {
  private QueryEncoder() {}

  public static String encode(Map<String, ?> params) {
    List<String> pairs = new ArrayList<>();
    if (params != null) {
      for (Map.Entry<String, ?> e : params.entrySet()) {
        add(e.getKey(), e.getValue(), pairs);
      }
    }
    return String.join("&", pairs);
  }

  private static void add(String key, Object value, List<String> pairs) {
    if (value == null) {
      return;
    }
    if (value instanceof Map) {
      for (Map.Entry<?, ?> e : ((Map<?, ?>) value).entrySet()) {
        add(key + "[" + e.getKey() + "]", e.getValue(), pairs);
      }
      return;
    }
    if (value instanceof Collection) {
      for (Object v : (Collection<?>) value) {
        add(key + "[]", v, pairs);
      }
      return;
    }
    if (value.getClass().isArray() && value instanceof Object[]) {
      for (Object v : (Object[]) value) {
        add(key + "[]", v, pairs);
      }
      return;
    }
    pairs.add(encodeKey(key) + "=" + encodeComponent(String.valueOf(value)));
  }

  /** RFC 3986 percent-encoding (space as %20). */
  public static String encodeComponent(String s) {
    return URLEncoder.encode(s, StandardCharsets.UTF_8)
        .replace("+", "%20")
        .replace("%7E", "~");
  }

  private static String encodeKey(String key) {
    return encodeComponent(key);
  }
}
