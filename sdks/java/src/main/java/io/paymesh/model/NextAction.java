package io.paymesh.model;

import com.fasterxml.jackson.databind.JsonNode;
import java.util.Map;

/**
 * Client action required to continue a payment (spec 03 §3.8). Wire shape:
 * {@code {"type":"upi_intent","upi_intent":{"intent_url":"upi://pay?..."}}}. Exactly one of the
 * typed getters is non-null for known types; unknown types have {@link NextActionType#UNKNOWN}
 * (see {@link #getTypeRaw()}). The hosted page / checkout.js handles every type, so most merchants
 * simply redirect to {@code payment.checkoutUrl}.
 */
public final class NextAction {
  private String type;
  private Redirect redirect;
  private UpiIntent upiIntent;
  private UpiQr upiQr;
  private UpiCollectPending upiCollectPending;
  private SdkHandoff sdkHandoff;
  private DisplayBankTransfer displayBankTransfer;
  private AwaitOtp awaitOtp;

  // Not annotated: an annotation on this accessor would affect the "type" property mapping.
  public NextActionType getType() {
    return NextActionType.fromValue(type);
  }

  public String getTypeRaw() {
    return type;
  }

  public Redirect getRedirect() {
    return redirect;
  }

  public UpiIntent getUpiIntent() {
    return upiIntent;
  }

  public UpiQr getUpiQr() {
    return upiQr;
  }

  public UpiCollectPending getUpiCollectPending() {
    return upiCollectPending;
  }

  public SdkHandoff getSdkHandoff() {
    return sdkHandoff;
  }

  public DisplayBankTransfer getDisplayBankTransfer() {
    return displayBankTransfer;
  }

  public AwaitOtp getAwaitOtp() {
    return awaitOtp;
  }

  /** {@code redirect}: hosted checkout, net banking, 3DS, wallets. */
  public static final class Redirect {
    private String url;
    private String method;
    private Map<String, String> formFields;

    public String getUrl() {
      return url;
    }

    /** GET or POST. */
    public String getMethod() {
      return method;
    }

    /** Fields to POST when method is POST. */
    public Map<String, String> getFormFields() {
      return formFields;
    }
  }

  /** {@code upi_intent}: UPI deep link for mobile. */
  public static final class UpiIntent {
    private String intentUrl;
    private Map<String, String> appSpecificUrls;
    private String expiresAt;

    public String getIntentUrl() {
      return intentUrl;
    }

    public Map<String, String> getAppSpecificUrls() {
      return appSpecificUrls;
    }

    public String getExpiresAt() {
      return expiresAt;
    }
  }

  /** {@code upi_qr}: dynamic QR payload for desktop/POS. */
  public static final class UpiQr {
    private String qrPayload;
    private String qrImageUrl;
    private String expiresAt;

    public String getQrPayload() {
      return qrPayload;
    }

    public String getQrImageUrl() {
      return qrImageUrl;
    }

    public String getExpiresAt() {
      return expiresAt;
    }
  }

  /** {@code upi_collect_pending}: collect request sent to the customer's VPA. */
  public static final class UpiCollectPending {
    private String vpaMasked;
    private String expiresAt;

    public String getVpaMasked() {
      return vpaMasked;
    }

    public String getExpiresAt() {
      return expiresAt;
    }
  }

  /** {@code sdk_handoff}: a provider browser SDK must run (handled by checkout.js). */
  public static final class SdkHandoff {
    private String provider;
    private JsonNode clientPayload;
    private String sdkMinVersion;

    public String getProvider() {
      return provider;
    }

    /** Opaque, provider-specific, browser-safe payload. */
    public JsonNode getClientPayload() {
      return clientPayload;
    }

    public String getSdkMinVersion() {
      return sdkMinVersion;
    }
  }

  /** {@code display_bank_transfer}: virtual account / bank transfer instructions. */
  public static final class DisplayBankTransfer {
    private String accountNumber;
    private String ifsc;
    private String routing;
    private String reference;
    private String expiresAt;

    public String getAccountNumber() {
      return accountNumber;
    }

    public String getIfsc() {
      return ifsc;
    }

    public String getRouting() {
      return routing;
    }

    public String getReference() {
      return reference;
    }

    public String getExpiresAt() {
      return expiresAt;
    }
  }

  /** {@code await_otp}: provider OTP flow exposed by API. */
  public static final class AwaitOtp {
    private Integer otpLength;
    private Integer resendAfter;

    public Integer getOtpLength() {
      return otpLength;
    }

    /** Seconds until an OTP resend is allowed. */
    public Integer getResendAfter() {
      return resendAfter;
    }
  }
}
