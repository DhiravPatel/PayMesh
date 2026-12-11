package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Customer;
import io.paymesh.model.PayMeshObject;
import io.paymesh.model.PaymentMethodToken;
import io.paymesh.net.ApiRequestor;
import io.paymesh.param.CustomerCreateParams;
import java.util.Map;

/** Customers and saved payment methods (spec 04 §4.6). */
public final class CustomerService extends BaseService {
  public CustomerService(ApiRequestor requestor) {
    super(requestor);
  }

  public Customer create(CustomerCreateParams params) {
    return create(params, RequestOptions.NONE);
  }

  public Customer create(CustomerCreateParams params, RequestOptions opts) {
    return request("POST", "/v1/customers", params, opts, Customer.class);
  }

  public Customer retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  /** {@code expand("customer_pii")} requires scope customers:read_pii. */
  public Customer retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/customers/%s", id), null, opts, Customer.class);
  }

  public Customer update(String id, CustomerCreateParams params) {
    return update(id, params, RequestOptions.NONE);
  }

  public Customer update(String id, CustomerCreateParams params, RequestOptions opts) {
    return request("PATCH", path("/v1/customers/%s", id), params, opts, Customer.class);
  }

  /** Anonymises the customer; payments are retained. */
  public Customer delete(String id) {
    return delete(id, RequestOptions.NONE);
  }

  public Customer delete(String id, RequestOptions opts) {
    return request("DELETE", path("/v1/customers/%s", id), null, opts, Customer.class);
  }

  public PagedList<Customer> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Customer> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/customers", params, opts, Customer.class);
  }

  public PagedList<PaymentMethodToken> listPaymentMethods(String id, Map<String, Object> params) {
    return listPaymentMethods(id, params, RequestOptions.NONE);
  }

  public PagedList<PaymentMethodToken> listPaymentMethods(String id, Map<String, Object> params, RequestOptions opts) {
    return list(path("/v1/customers/%s/payment_methods", id), params, opts, PaymentMethodToken.class);
  }

  public PayMeshObject deletePaymentMethod(String id, String paymentMethodId) {
    return deletePaymentMethod(id, paymentMethodId, RequestOptions.NONE);
  }

  public PayMeshObject deletePaymentMethod(String id, String paymentMethodId, RequestOptions opts) {
    return requestObject("DELETE", path("/v1/customers/%s/payment_methods/%s", id, paymentMethodId), null, opts);
  }

  /**
   * {@code POST /v1/customers/{id}/data_export}: queues an export of everything PayMesh holds about
   * the customer, in clear, for a data subject's access request ({@code objects}
   * {@code ["customer_data"]}, {@code format} {@code json}). Needs the {@code exports:write} and
   * {@code customers:read_pii} scopes. Download the file with
   * {@code admin().exports().download(id)} once the export is {@code completed}.
   */
  public PayMeshObject exportData(String id) {
    return exportData(id, RequestOptions.NONE);
  }

  public PayMeshObject exportData(String id, RequestOptions opts) {
    return requestObject("POST", path("/v1/customers/%s/data_export", id), null, opts);
  }
}
