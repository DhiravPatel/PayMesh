package io.paymesh.service;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.NullNode;
import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.exception.ApiException;
import io.paymesh.exception.PayMeshException;
import io.paymesh.model.ApiResource;
import io.paymesh.model.PayMeshObject;
import io.paymesh.net.ApiRequestor;
import io.paymesh.net.ApiResponse;
import io.paymesh.net.QueryEncoder;
import io.paymesh.param.ApiParams;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/** Shared request/decoding helpers for resource services. */
public abstract class BaseService {
  protected final ApiRequestor requestor;

  protected BaseService(ApiRequestor requestor) {
    this.requestor = requestor;
  }

  protected <T extends ApiResource> T request(String method, String path, Object params, RequestOptions opts, Class<T> cls) {
    Object body = params instanceof ApiParams ? ((ApiParams) params).toMap() : params;
    ApiResponse response = requestor.request(method, path, body, opts == null ? RequestOptions.NONE : opts);
    return decode(response.jsonBodyOrEmpty(), response, cls);
  }

  protected PayMeshObject requestObject(String method, String path, Object params, RequestOptions opts) {
    return request(method, path, params, opts, PayMeshObject.class);
  }

  protected <T extends ApiResource> PagedList<T> list(String path, Map<String, Object> params, RequestOptions opts, Class<T> cls) {
    final Map<String, Object> query = params == null ? new LinkedHashMap<>() : new LinkedHashMap<>(params);
    final RequestOptions o = opts == null ? RequestOptions.NONE : opts;
    ApiResponse response = requestor.request("GET", path, query, o);
    JsonNode body = response.jsonBodyOrEmpty();
    List<T> items = new ArrayList<>();
    for (JsonNode item : body.path("data")) {
      items.add(decode(item, null, cls));
    }
    String cursor = body.path("next_cursor").isTextual() ? body.get("next_cursor").asText() : null;
    if ((cursor == null || cursor.isEmpty()) && body.path("data").size() > 0) {
      JsonNode last = body.path("data").get(body.path("data").size() - 1);
      cursor = last.path("id").isTextual() ? last.get("id").asText() : null;
    }
    return new PagedList<>(items, body.path("has_more").asBoolean(false), cursor, response, next -> {
      Map<String, Object> nextQuery = new LinkedHashMap<>(query);
      nextQuery.put("starting_after", next);
      return list(path, nextQuery, o, cls);
    });
  }

  /**
   * A list answer that has no further pages to fetch: the list a POST returns, or a GET list without {@code limit} and {@code
   * starting_after}. {@link PagedList#nextPage()} returns null.
   */
  protected <T extends ApiResource> PagedList<T> requestList(
      String method, String path, Object params, RequestOptions opts, Class<T> cls) {
    Object body = params instanceof ApiParams ? ((ApiParams) params).toMap() : params;
    ApiResponse response = requestor.request(method, path, body, opts == null ? RequestOptions.NONE : opts);
    JsonNode json = response.jsonBodyOrEmpty();
    List<T> items = new ArrayList<>();
    for (JsonNode item : json.path("data")) {
      items.add(decode(item, null, cls));
    }
    String cursor = json.path("next_cursor").isTextual() ? json.get("next_cursor").asText() : null;
    return new PagedList<>(items, json.path("has_more").asBoolean(false), cursor, response, null);
  }

  @SuppressWarnings("unchecked")
  protected <T extends ApiResource> T decode(JsonNode node, ApiResponse response, Class<T> cls) {
    if (cls == PayMeshObject.class) {
      return (T) PayMeshObject.of(node, response);
    }
    try {
      T obj = requestor.mapper().treeToValue(node, cls);
      obj.attach(node, response);
      return obj;
    } catch (JsonProcessingException e) {
      throw new ApiException(
          "Could not decode " + cls.getSimpleName() + " from PayMesh response",
          new PayMeshException.Builder().code("invalid_response").requestId(response == null ? null : response.getRequestId()),
          e);
    }
  }

  /**
   * Builds a path with URL-encoded IDs ({@code /} too): {@code path("/v1/payments/%s/capture", id)}. An ID of {@code .} or
   * {@code ..} is refused: it would point the request at another route.
   */
  protected static String path(String format, String... ids) {
    Object[] enc = new Object[ids.length];
    for (int i = 0; i < ids.length; i++) {
      if (ids[i] == null || ids[i].isEmpty()) {
        throw new IllegalArgumentException("id must not be empty");
      }
      if (ids[i].equals(".") || ids[i].equals("..")) {
        throw new IllegalArgumentException("id must not be \"" + ids[i] + "\"");
      }
      enc[i] = QueryEncoder.encodeComponent(ids[i]);
    }
    return String.format(format, enc);
  }

  /** {@code params} with an explicit JSON null for each of {@code keys} mapped to null, which would be left out otherwise. */
  protected static Map<String, Object> keepNulls(Map<String, Object> params, String... keys) {
    Map<String, Object> out = params;
    for (String key : keys) {
      if (params != null && params.containsKey(key) && params.get(key) == null) {
        if (out == params) {
          out = new LinkedHashMap<>(params);
        }
        out.put(key, NullNode.getInstance());
      }
    }
    return out;
  }

  protected static Map<String, Object> map(String key, Object value) {
    Map<String, Object> m = new LinkedHashMap<>();
    if (value != null) {
      m.put(key, value);
    }
    return m;
  }
}
