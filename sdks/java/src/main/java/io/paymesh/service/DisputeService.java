package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Dispute;
import io.paymesh.model.DisputeDefenseReason;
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

  /**
   * Saves evidence, e.g. {@code {"explanation": "...", "file_ids": ["file_..."], "file_types": {"file_...": "receipt"}}}.
   * Where {@link io.paymesh.model.DisputeAnswer#isDefenseReasons()} is true (Adyen), also send
   * {@code "defense_reason"} (a code from {@link #listDefenseReasons(String)}; {@code ""} removes the
   * saved one) and {@code "document_types": {"file_...": "<document type>"}}.
   * With {@code "submit": true} it is sent to the provider, which is final.
   */
  public Dispute submitEvidence(String id, Map<String, Object> evidence) {
    return submitEvidence(id, evidence, RequestOptions.NONE);
  }

  public Dispute submitEvidence(String id, Map<String, Object> evidence, RequestOptions opts) {
    return request("POST", path("/v1/disputes/%s/evidence", id), evidence, opts, Dispute.class);
  }

  /**
   * Lists the provider's defence reasons, where {@link io.paymesh.model.DisputeAnswer#isDefenseReasons()}
   * is true (Adyen). Other providers answer {@code capability_not_supported}.
   */
  public PagedList<DisputeDefenseReason> listDefenseReasons(String id) {
    return listDefenseReasons(id, RequestOptions.NONE);
  }

  public PagedList<DisputeDefenseReason> listDefenseReasons(String id, RequestOptions opts) {
    return list(path("/v1/disputes/%s/defense_reasons", id), null, opts, DisputeDefenseReason.class);
  }

  /** Concedes the dispute at the provider. This cannot be undone. */
  public Dispute accept(String id) {
    return accept(id, RequestOptions.NONE);
  }

  public Dispute accept(String id, RequestOptions opts) {
    return request("POST", path("/v1/disputes/%s/accept", id), null, opts, Dispute.class);
  }

  /** Records a dispute that was accepted in the provider's dashboard. Nothing is sent. */
  public Dispute recordAccepted(String id) {
    return recordAccepted(id, RequestOptions.NONE);
  }

  public Dispute recordAccepted(String id, RequestOptions opts) {
    return request("POST", path("/v1/disputes/%s/accept", id), Map.of("handled_externally", true), opts, Dispute.class);
  }
}
