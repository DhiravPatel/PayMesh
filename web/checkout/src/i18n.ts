/** String tables. Every user-visible string goes through `t()` and is set via textContent. */

const en = {
  loading: "Loading payment options…",
  chooseMethod: "Choose a payment method",
  pay: "Pay {amount}",
  paying: "Starting payment…",
  amountDue: "Amount to pay",
  method_upi: "UPI",
  method_card: "Card",
  method_netbanking: "Net banking",
  method_wallet: "Wallet",
  method_emi: "EMI",
  method_bnpl: "Pay later",
  method_bank_transfer: "Bank transfer",
  method_international_apm: "Other methods",
  flow_intent: "Pay with a UPI app",
  flow_qr: "Scan a QR code",
  flow_collect: "Enter UPI ID",
  flow_card: "Card EMI",
  flow_cardless: "Cardless EMI",
  flow_virtual_account: "Virtual account",
  upiFlow: "How would you like to pay with UPI?",
  vpaLabel: "UPI ID (for example name@bank)",
  vpaInvalid: "Enter a valid UPI ID, for example name@bank.",
  bankLabel: "Select your bank",
  bankPlaceholder: "Select a bank",
  bankRequired: "Please select a bank.",
  bankUnavailable: "{name} — temporarily unavailable",
  emiKind: "EMI type",
  transferKind: "Transfer type",
  openUpiApp: "Open UPI app",
  openApp: "Pay with {app}",
  intentHelp: "Approve the payment in your UPI app, then return to this page.",
  desktopIntentHelp: "UPI apps run on your phone. Scan the QR code with any UPI app instead.",
  showQr: "Show QR code",
  qrLabel: "UPI payment QR code",
  qrHelp: "Scan this QR code with any UPI app and approve the payment.",
  expiresIn: "Expires in {time}",
  expired: "This request has expired.",
  collectHelp: "We sent a payment request to {vpa}. Open your UPI app and approve it.",
  redirecting: "Redirecting you to complete the payment…",
  continue: "Continue",
  handoffLoading: "Loading secure payment form…",
  handoffFailed: "The payment form could not be loaded.",
  bankTransferHelp: "Transfer the exact amount to the account below. Use the reference so we can match your payment.",
  accountNumber: "Account number",
  ifsc: "IFSC",
  routing: "Routing number",
  reference: "Reference",
  beneficiary: "Beneficiary",
  bankName: "Bank",
  amount: "Amount",
  copy: "Copy",
  copied: "Copied {label}",
  otpLabel: "Enter the {n}-digit OTP",
  otpSubmit: "Verify OTP",
  otpResend: "Resend OTP",
  otpResendIn: "Resend OTP in {time}",
  otpInvalid: "Enter the {n}-digit OTP.",
  simulatorHelp: "Test mode: there is no real UPI app to approve in. Approve or decline in the sandbox simulator; this page updates by itself.",
  openSimulator: "Open the sandbox simulator",
  waiting: "Waiting for payment confirmation…",
  processing: "Your payment is being processed. Please do not close this page.",
  succeeded: "Payment successful.",
  authorized: "Payment authorised.",
  failed: "Payment failed.",
  cancelled: "Payment cancelled.",
  sessionExpired: "This checkout session has expired.",
  sessionClosed: "This checkout session is closed.",
  sessionComplete: "This checkout session is complete.",
  tryAnother: "Try another method",
  retry: "Retry",
  newAction: "Your payment needs another step. Please continue below.",
  unknownAction: "Please complete the payment on the next screen.",
  errorGeneric: "Something went wrong. Please try again.",
  errorNetwork: "Network problem. Check your connection and try again.",
  errorLoad: "We could not load this checkout.",
  status: "Status: {status}",
  fail_upi_customer_declined: "Payment was declined in your UPI app.",
  fail_upi_timeout_customer: "Payment request expired. Please try again.",
  fail_upi_vpa_invalid: "Check your UPI ID.",
  fail_upi_daily_limit_exceeded: "UPI limit reached. Try another method.",
  fail_insufficient_funds: "Insufficient balance.",
  fail_upi_bank_unavailable: "Your bank is not responding. Try again or use another method.",
  fail_netbanking_bank_unavailable: "Your bank is not responding. Try again or use another method.",
  fail_provider_unavailable: "Payment service unavailable. Try again.",
  fail_card_declined: "Your card was declined.",
  fail_authentication_failed: "Authentication failed.",
  fail_expired: "Payment request expired. Please try again.",
};

export type StringKey = keyof typeof en;

const hi: Record<StringKey, string> = {
  loading: "भुगतान विकल्प लोड हो रहे हैं…",
  chooseMethod: "भुगतान का तरीका चुनें",
  pay: "{amount} का भुगतान करें",
  paying: "भुगतान शुरू हो रहा है…",
  amountDue: "भुगतान राशि",
  method_upi: "UPI",
  method_card: "कार्ड",
  method_netbanking: "नेट बैंकिंग",
  method_wallet: "वॉलेट",
  method_emi: "ईएमआई",
  method_bnpl: "बाद में भुगतान करें",
  method_bank_transfer: "बैंक ट्रांसफ़र",
  method_international_apm: "अन्य तरीके",
  flow_intent: "UPI ऐप से भुगतान करें",
  flow_qr: "QR कोड स्कैन करें",
  flow_collect: "UPI ID दर्ज करें",
  flow_card: "कार्ड ईएमआई",
  flow_cardless: "कार्डलेस ईएमआई",
  flow_virtual_account: "वर्चुअल खाता",
  upiFlow: "आप UPI से कैसे भुगतान करना चाहेंगे?",
  vpaLabel: "UPI ID (उदाहरण: name@bank)",
  vpaInvalid: "मान्य UPI ID दर्ज करें, जैसे name@bank।",
  bankLabel: "अपना बैंक चुनें",
  bankPlaceholder: "बैंक चुनें",
  bankRequired: "कृपया एक बैंक चुनें।",
  bankUnavailable: "{name} — अस्थायी रूप से उपलब्ध नहीं",
  emiKind: "ईएमआई प्रकार",
  transferKind: "ट्रांसफ़र प्रकार",
  openUpiApp: "UPI ऐप खोलें",
  openApp: "{app} से भुगतान करें",
  intentHelp: "अपने UPI ऐप में भुगतान स्वीकृत करें, फिर इस पेज पर लौटें।",
  desktopIntentHelp: "UPI ऐप आपके फ़ोन पर चलते हैं। इसके बजाय किसी भी UPI ऐप से QR कोड स्कैन करें।",
  showQr: "QR कोड दिखाएँ",
  qrLabel: "UPI भुगतान QR कोड",
  qrHelp: "किसी भी UPI ऐप से यह QR कोड स्कैन करें और भुगतान स्वीकृत करें।",
  expiresIn: "{time} में समाप्त",
  expired: "यह अनुरोध समाप्त हो गया है।",
  collectHelp: "हमने {vpa} पर भुगतान अनुरोध भेजा है। अपना UPI ऐप खोलें और इसे स्वीकृत करें।",
  redirecting: "भुगतान पूरा करने के लिए आपको आगे भेजा जा रहा है…",
  continue: "जारी रखें",
  handoffLoading: "सुरक्षित भुगतान फ़ॉर्म लोड हो रहा है…",
  handoffFailed: "भुगतान फ़ॉर्म लोड नहीं हो सका।",
  bankTransferHelp: "नीचे दिए गए खाते में सटीक राशि ट्रांसफ़र करें। संदर्भ का उपयोग करें ताकि हम आपका भुगतान मिला सकें।",
  accountNumber: "खाता संख्या",
  ifsc: "IFSC",
  routing: "रूटिंग नंबर",
  reference: "संदर्भ",
  beneficiary: "लाभार्थी",
  bankName: "बैंक",
  amount: "राशि",
  copy: "कॉपी करें",
  copied: "{label} कॉपी किया गया",
  otpLabel: "{n} अंकों का OTP दर्ज करें",
  otpSubmit: "OTP सत्यापित करें",
  otpResend: "OTP दोबारा भेजें",
  otpResendIn: "{time} में OTP दोबारा भेजें",
  otpInvalid: "{n} अंकों का OTP दर्ज करें।",
  simulatorHelp: "टेस्ट मोड: स्वीकृति के लिए कोई असली UPI ऐप नहीं है। सैंडबॉक्स सिम्युलेटर में स्वीकार या अस्वीकार करें; यह पेज अपने आप अपडेट होगा।",
  openSimulator: "सैंडबॉक्स सिम्युलेटर खोलें",
  waiting: "भुगतान की पुष्टि की प्रतीक्षा है…",
  processing: "आपका भुगतान प्रोसेस हो रहा है। कृपया यह पेज बंद न करें।",
  succeeded: "भुगतान सफल रहा।",
  authorized: "भुगतान अधिकृत हुआ।",
  failed: "भुगतान विफल रहा।",
  cancelled: "भुगतान रद्द किया गया।",
  sessionExpired: "यह चेकआउट सत्र समाप्त हो गया है।",
  sessionClosed: "यह चेकआउट सत्र बंद है।",
  sessionComplete: "यह चेकआउट सत्र पूरा हो गया है।",
  tryAnother: "दूसरा तरीका आज़माएँ",
  retry: "फिर से कोशिश करें",
  newAction: "आपके भुगतान के लिए एक और चरण आवश्यक है। कृपया नीचे जारी रखें।",
  unknownAction: "कृपया अगली स्क्रीन पर भुगतान पूरा करें।",
  errorGeneric: "कुछ गलत हो गया। कृपया फिर से कोशिश करें।",
  errorNetwork: "नेटवर्क समस्या। अपना कनेक्शन जाँचें और फिर से कोशिश करें।",
  errorLoad: "हम यह चेकआउट लोड नहीं कर सके।",
  status: "स्थिति: {status}",
  fail_upi_customer_declined: "आपके UPI ऐप में भुगतान अस्वीकार कर दिया गया।",
  fail_upi_timeout_customer: "भुगतान अनुरोध समाप्त हो गया। कृपया फिर से कोशिश करें।",
  fail_upi_vpa_invalid: "अपनी UPI ID जाँचें।",
  fail_upi_daily_limit_exceeded: "UPI सीमा पूरी हो गई। दूसरा तरीका आज़माएँ।",
  fail_insufficient_funds: "अपर्याप्त शेष राशि।",
  fail_upi_bank_unavailable: "आपका बैंक जवाब नहीं दे रहा है। फिर से कोशिश करें या दूसरा तरीका अपनाएँ।",
  fail_netbanking_bank_unavailable: "आपका बैंक जवाब नहीं दे रहा है। फिर से कोशिश करें या दूसरा तरीका अपनाएँ।",
  fail_provider_unavailable: "भुगतान सेवा उपलब्ध नहीं है। फिर से कोशिश करें।",
  fail_card_declined: "आपका कार्ड अस्वीकार कर दिया गया।",
  fail_authentication_failed: "प्रमाणीकरण विफल रहा।",
  fail_expired: "भुगतान अनुरोध समाप्त हो गया। कृपया फिर से कोशिश करें।",
};

const TABLES: Record<string, Record<StringKey, string>> = { "en-IN": en, "hi-IN": hi };

export const SUPPORTED_LOCALES = Object.keys(TABLES);

export type Translate = (key: StringKey, vars?: Record<string, string | number>) => string;

/** Resolves `hi`, `hi-IN`, `en`, `en-US`… to a supported table; default en-IN. */
export function resolveLocale(...candidates: Array<string | undefined>): string {
  for (const c of candidates) {
    if (!c) continue;
    if (TABLES[c]) return c;
    const lang = c.toLowerCase().split("-")[0];
    const match = SUPPORTED_LOCALES.find((l) => l.toLowerCase().startsWith(lang + "-"));
    if (match) return match;
  }
  return "en-IN";
}

export function translator(locale: string): Translate {
  const table = TABLES[locale] || en;
  return (key, vars) => {
    let s = table[key] ?? en[key] ?? key;
    if (vars) for (const k of Object.keys(vars)) s = s.split(`{${k}}`).join(String(vars[k]));
    return s;
  };
}

/** Customer-facing failure message for a normalized failure code, if one exists. */
export function failureKey(code: string | undefined): StringKey | null {
  if (!code) return null;
  const key = ("fail_" + code) as StringKey;
  return key in en ? key : null;
}
