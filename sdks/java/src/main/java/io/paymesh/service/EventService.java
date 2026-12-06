package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Event;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/** Events (spec 04 §4.10): recover missed webhooks. */
public final class EventService extends BaseService {
  public EventService(ApiRequestor requestor) {
    super(requestor);
  }

  public Event retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public Event retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/events/%s", id), null, opts, Event.class);
  }

  /** e.g. {@code type=payment.succeeded}, {@code created={gte=...}}. */
  public PagedList<Event> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Event> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/events", params, opts, Event.class);
  }
}
