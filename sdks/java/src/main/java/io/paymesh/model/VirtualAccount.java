package io.paymesh.model;

import java.util.List;
import java.util.Map;

/**
 * A bank account number (and IFSC), or a UPI ID, that customers pay into. Its credits are payments with {@code
 * virtual_account_id}.
 */
public class VirtualAccount extends ApiResource {
  private String id;
  private String object;
  private String status;
  private List<String> receivers;
  private BankAccount bankAccount;
  private String vpa;
  private String currency;
  private String name;
  private String description;
  private String reference;
  private String customerId;
  private String connectionId;
  private String provider;
  private String expiresAt;
  private String closeReason;
  private String closedAt;
  private String failureMessage;
  private int paymentsCount;
  private long amountReceived;
  private Map<String, String> metadata;
  private boolean livemode;
  private String createdAt;
  private String updatedAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** {@code creating} until the provider confirms the account, {@code active}, {@code closed}, or {@code failed} when the provider refused it. */
  public String getStatus() {
    return status;
  }

  /** {@code bank_account} (an account number with IFSC) and/or {@code vpa} (a UPI ID). */
  public List<String> getReceivers() {
    return receivers;
  }

  /** Where customers send a bank transfer, for a {@code bank_account} receiver; null otherwise. */
  public BankAccount getBankAccount() {
    return bankAccount;
  }

  /** The UPI ID customers can pay, for a {@code vpa} receiver. */
  public String getVpa() {
    return vpa;
  }

  public String getCurrency() {
    return currency;
  }

  public String getName() {
    return name;
  }

  public String getDescription() {
    return description;
  }

  /** Your reference, unique in the account and mode. Credits start their {@code order_id} with it. */
  public String getReference() {
    return reference;
  }

  public String getCustomerId() {
    return customerId;
  }

  public String getConnectionId() {
    return connectionId;
  }

  /** The adapter of the connection, e.g. {@code razorpay}. */
  public String getProvider() {
    return provider;
  }

  /** When the account closes; null when it stays open until closed. */
  public String getExpiresAt() {
    return expiresAt;
  }

  /** Why a closed account closed: {@code closed}, {@code expired}, or {@code idle} when the provider closed it after long without credits. */
  public String getCloseReason() {
    return closeReason;
  }

  public String getClosedAt() {
    return closedAt;
  }

  /** Why a failed account was not opened. */
  public String getFailureMessage() {
    return failureMessage;
  }

  /** Credits received. */
  public int getPaymentsCount() {
    return paymentsCount;
  }

  /** Their sum in minor units, before refunds. */
  public long getAmountReceived() {
    return amountReceived;
  }

  public Map<String, String> getMetadata() {
    return metadata;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public String getUpdatedAt() {
    return updatedAt;
  }

  /** Where customers send a bank transfer. Give it to your customer; it is not secret. */
  public static final class BankAccount {
    private String accountNumber;
    private String ifsc;
    private String bankName;
    private String beneficiaryName;

    public String getAccountNumber() {
      return accountNumber;
    }

    public String getIfsc() {
      return ifsc;
    }

    public String getBankName() {
      return bankName;
    }

    public String getBeneficiaryName() {
      return beneficiaryName;
    }
  }
}
