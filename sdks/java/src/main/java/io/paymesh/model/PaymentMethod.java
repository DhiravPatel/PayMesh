package io.paymesh.model;

import com.fasterxml.jackson.databind.JsonNode;

/**
 * Payment method object (spec 04 §4.3.2), used both in requests and responses.
 *
 * <pre>{@code PaymentMethod.upi(UpiFlow.INTENT)  PaymentMethod.netbanking("HDFC")  PaymentMethod.cardToken("pmt_...")}</pre>
 */
public final class PaymentMethod {
  private String type;
  private Upi upi;
  private Card card;
  private Netbanking netbanking;
  private Wallet wallet;
  private Emi emi;
  private Bnpl bnpl;
  private BankTransfer bankTransfer;
  private JsonNode details;

  public PaymentMethod() {}

  private PaymentMethod(String type) {
    this.type = type;
  }

  public static PaymentMethod upi(UpiFlow flow) {
    PaymentMethod pm = new PaymentMethod("upi");
    pm.upi = new Upi();
    pm.upi.flow = flow;
    return pm;
  }

  /** UPI collect (only where the routed connection supports it). */
  public static PaymentMethod upiCollect(String vpa) {
    PaymentMethod pm = upi(UpiFlow.COLLECT);
    pm.upi.vpa = vpa;
    return pm;
  }

  /** Saved card token ({@code pmt_...}). */
  public static PaymentMethod cardToken(String token) {
    PaymentMethod pm = new PaymentMethod("card");
    pm.card = new Card();
    pm.card.token = token;
    return pm;
  }

  /** Card details collected on the provider-hosted page / provider SDK. */
  public static PaymentMethod cardProviderHosted() {
    PaymentMethod pm = new PaymentMethod("card");
    pm.card = new Card();
    pm.card.providerHosted = Boolean.TRUE;
    return pm;
  }

  /** Net banking with a PayMesh bank code (IFSC prefix, e.g. HDFC, SBIN). */
  public static PaymentMethod netbanking(String bankCode) {
    PaymentMethod pm = new PaymentMethod("netbanking");
    pm.netbanking = new Netbanking();
    pm.netbanking.bankCode = bankCode;
    return pm;
  }

  public static PaymentMethod wallet(String provider) {
    PaymentMethod pm = new PaymentMethod("wallet");
    pm.wallet = new Wallet();
    pm.wallet.provider = provider;
    return pm;
  }

  /** {@code kind}: card or cardless. */
  public static PaymentMethod emi(String kind, Integer tenureMonths, String bankCode) {
    PaymentMethod pm = new PaymentMethod("emi");
    pm.emi = new Emi();
    pm.emi.kind = kind;
    pm.emi.tenureMonths = tenureMonths;
    pm.emi.bankCode = bankCode;
    return pm;
  }

  public static PaymentMethod bnpl(String provider) {
    PaymentMethod pm = new PaymentMethod("bnpl");
    pm.bnpl = new Bnpl();
    pm.bnpl.provider = provider;
    return pm;
  }

  /** {@code kind}: virtual_account, sepa or ach. */
  public static PaymentMethod bankTransfer(String kind) {
    PaymentMethod pm = new PaymentMethod("bank_transfer");
    pm.bankTransfer = new BankTransfer();
    pm.bankTransfer.kind = kind;
    return pm;
  }

  public String getType() {
    return type;
  }

  public Upi getUpi() {
    return upi;
  }

  public Card getCard() {
    return card;
  }

  public Netbanking getNetbanking() {
    return netbanking;
  }

  public Wallet getWallet() {
    return wallet;
  }

  public Emi getEmi() {
    return emi;
  }

  public Bnpl getBnpl() {
    return bnpl;
  }

  public BankTransfer getBankTransfer() {
    return bankTransfer;
  }

  /**
   * Provider-reported masked method details (responses only). A credit to a virtual account has {@code bank_transfer} ({@code
   * mode}, {@code payer_account_last4}, {@code payer_ifsc}), e.g. {@code getDetails().path("bank_transfer").path("mode").asText()},
   * and the flat {@code transfer_mode}, {@code payer_account_last4} and {@code payer_ifsc}.
   */
  public JsonNode getDetails() {
    return details;
  }

  /** UPI options. */
  public static final class Upi {
    private UpiFlow flow;
    private String vpa;
    private String payerVpaMasked;

    public UpiFlow getFlow() {
      return flow;
    }

    public String getVpa() {
      return vpa;
    }

    /** Masked payer VPA (responses), e.g. {@code cu****@okbank}. */
    public String getPayerVpaMasked() {
      return payerVpaMasked;
    }
  }

  /** Card options. */
  public static final class Card {
    private String token;
    private String networkPreference;
    private Boolean providerHosted;
    private Integer installments;

    public String getToken() {
      return token;
    }

    public String getNetworkPreference() {
      return networkPreference;
    }

    public Boolean getProviderHosted() {
      return providerHosted;
    }

    public Integer getInstallments() {
      return installments;
    }
  }

  /** Net banking options. */
  public static final class Netbanking {
    private String bankCode;

    public String getBankCode() {
      return bankCode;
    }
  }

  /** Wallet options. {@code flow} is optional: empty means any flow the connection declares. */
  public static final class Wallet {
    private String provider;
    private String flow;

    public String getProvider() {
      return provider;
    }

    public String getFlow() {
      return flow;
    }
  }

  /** EMI options. */
  public static final class Emi {
    private String kind;
    private Integer tenureMonths;
    private String bankCode;

    public String getKind() {
      return kind;
    }

    public Integer getTenureMonths() {
      return tenureMonths;
    }

    public String getBankCode() {
      return bankCode;
    }
  }

  /** BNPL options. */
  public static final class Bnpl {
    private String provider;

    public String getProvider() {
      return provider;
    }
  }

  /** Bank transfer options. */
  public static final class BankTransfer {
    private String kind;

    public String getKind() {
      return kind;
    }
  }
}
