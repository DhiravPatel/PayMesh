package io.paymesh.model;

import com.fasterxml.jackson.databind.JsonNode;
import io.paymesh.net.ApiResponse;

/** Untyped API object (used for admin endpoints and timelines). Read fields via {@link #get}. */
public final class PayMeshObject extends ApiResource {
  public static PayMeshObject of(JsonNode node, ApiResponse response) {
    PayMeshObject o = new PayMeshObject();
    o.attach(node, response);
    return o;
  }

  /** Field value, or a missing node (never null). */
  public JsonNode get(String field) {
    return getRawJson() == null ? com.fasterxml.jackson.databind.node.MissingNode.getInstance() : getRawJson().path(field);
  }

  public String getId() {
    return getRawString("id");
  }

  @Override
  public String toString() {
    return String.valueOf(getRawJson());
  }
}
