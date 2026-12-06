package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Dispute;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/** Disputes (spec 04 §4.9). */
public final class DisputeService extends BaseService {
  public DisputeService(ApiRequestor requestor) {
    super(requestor);
  }

  public Dispute retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public Dispute retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/disputes/%s", id), null, opts, Dispute.class);
  }

  public PagedList<Dispute> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Dispute> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/disputes", params, opts, Dispute.class);
  }

  /** Evidence referencing uploaded files, e.g. {@code {"file_ids": ["file_..."], "note": "..."}}. */
  public Dispute submitEvidence(String id, Map<String, Object> evidence) {
    return submitEvidence(id, evidence, RequestOptions.NONE);
  }

  public Dispute submitEvidence(String id, Map<String, Object> evidence, RequestOptions opts) {
    return request("POST", path("/v1/disputes/%s/evidence", id), evidence, opts, Dispute.class);
  }

  public Dispute accept(String id) {
    return accept(id, RequestOptions.NONE);
  }

  public Dispute accept(String id, RequestOptions opts) {
    return request("POST", path("/v1/disputes/%s/accept", id), null, opts, Dispute.class);
  }
}
