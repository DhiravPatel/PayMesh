package io.paymesh.model;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.databind.JsonNode;
import io.paymesh.net.Json;

/**
 * Event envelope (spec 07 §7.2.1). Delivery is at-least-once: deduplicate on {@link #getId()} and
 * use {@link #getSequence()} to ignore stale events per object.
 */
public final class Event extends ApiResource {
  private String id;
  private String object;
  private String type;
  private String apiVersion;
  private String createdAt;
  private boolean livemode;
  private String tenantId;
  private Data data;
  private Long sequence;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** e.g. {@code payment.succeeded}; new types may appear in later API versions. */
  public String getType() {
    return type;
  }

  public String getApiVersion() {
    return apiVersion;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getTenantId() {
    return tenantId;
  }

  public Data getData() {
    return data;
  }

  public Long getSequence() {
    return sequence;
  }

  /** Deserialises {@code data.object} into a model class (e.g. {@code Payment.class}). */
  public <T extends ApiResource> T getDataObject(Class<T> cls) {
    if (data == null || data.object == null || data.object.isNull()) {
      return null;
    }
    try {
      T obj = Json.MAPPER.treeToValue(data.object, cls);
      obj.attach(data.object, null);
      return obj;
    } catch (JsonProcessingException e) {
      throw new IllegalStateException("event data.object is not a " + cls.getSimpleName(), e);
    }
  }

  public Payment getDataObjectAsPayment() {
    return getDataObject(Payment.class);
  }

  public Refund getDataObjectAsRefund() {
    return getDataObject(Refund.class);
  }

  public PaymentLink getDataObjectAsPaymentLink() {
    return getDataObject(PaymentLink.class);
  }

  /** {@code payment_page_order.paid}. */
  public PaymentPageOrder getDataObjectAsPaymentPageOrder() {
    return getDataObject(PaymentPageOrder.class);
  }

  /** {@code batch.completed}. */
  public Batch getDataObjectAsBatch() {
    return getDataObject(Batch.class);
  }

  /** {@code qr_code.created} and {@code qr_code.closed}. */
  public QRCode getDataObjectAsQRCode() {
    return getDataObject(QRCode.class);
  }

  /** {@code virtual_account.created} and {@code virtual_account.closed}. */
  public VirtualAccount getDataObjectAsVirtualAccount() {
    return getDataObject(VirtualAccount.class);
  }

  /** {@code transfer.processed}, {@code transfer.failed} and {@code transfer.reversed}. */
  public Transfer getDataObjectAsTransfer() {
    return getDataObject(Transfer.class);
  }

  /** {@code transfer_plan.failed}. */
  public TransferPlan getDataObjectAsTransferPlan() {
    return getDataObject(TransferPlan.class);
  }

  /** {@code refund_transfer_reversal.failed}. */
  public RefundTransferReversal getDataObjectAsRefundTransferReversal() {
    return getDataObject(RefundTransferReversal.class);
  }

  /** {@code payment_method.attached} and {@code payment_method.detached}. */
  public PaymentMethodToken getDataObjectAsPaymentMethodToken() {
    return getDataObject(PaymentMethodToken.class);
  }

  /** {@code data}: the object plus optional previous attributes / attempt / payment. */
  public static final class Data {
    private JsonNode object;
    private JsonNode previousAttributes;
    private JsonNode attempt;
    private JsonNode payment;

    public JsonNode getObject() {
      return object;
    }

    public JsonNode getPreviousAttributes() {
      return previousAttributes;
    }

    public JsonNode getAttempt() {
      return attempt;
    }

    /** {@code payment_link.paid}: the payment that succeeded, {@code {id, amount}}. */
    public JsonNode getPayment() {
      return payment;
    }
  }
}
