package io.paymesh.model;

import java.util.Map;

/** A customer (spec 04 §4.6). PII is masked unless expanded with customers:read_pii. */
public class Customer extends ApiResource {
  private String id;
  private String object;
  private String reference;
  private String name;
  private String email;
  private String phone;
  private String taxId;
  private Address address;
  private Map<String, String> metadata;
  private boolean anonymised;
  private String createdAt;
  private boolean livemode;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getReference() {
    return reference;
  }

  public String getName() {
    return name;
  }

  public String getEmail() {
    return email;
  }

  public String getPhone() {
    return phone;
  }

  /** Tax number for invoices (in India the GSTIN). */
  public String getTaxId() {
    return taxId;
  }

  /** Address for invoices; only state and country unless PII is expanded. */
  public Address getAddress() {
    return address;
  }

  public Map<String, String> getMetadata() {
    return metadata;
  }

  public boolean isAnonymised() {
    return anonymised;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public boolean isLivemode() {
    return livemode;
  }
}
