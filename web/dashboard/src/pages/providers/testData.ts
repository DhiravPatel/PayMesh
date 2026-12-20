/** How to pay in each provider's test mode, from the provider's own documentation. */
export const TEST_DATA: Record<string, { pay: string[]; docs?: string }> = {
  sandbox: { pay: ['Choose any method, then pick the result on the simulator page. No card is needed.'] },
  razorpay: {
    pay: ['Card 4100 2800 0000 1007, any future expiry, any CVV, and any OTP of 4 to 10 digits', 'UPI ID success@razorpay', 'Refund less than you paid: the fee is already off a new account’s balance'],
    docs: 'https://razorpay.com/docs/payments/payments/test-card-details/',
  },
  cashfree: {
    pay: ['Card 4576 2389 1277 1450, expiry 03/2028, CVV 123, OTP 111000', 'UPI ID testsuccess@gocash'],
    docs: 'https://www.cashfree.com/docs/payments/online/resources/sandbox-environment',
  },
  payu: {
    pay: ['Card 5123 4567 8901 2346, expiry 05/30, CVV 123, OTP 123456', 'UPI ID anything@payu', 'Refund between INR 100 and INR 200: PayU’s test server makes smaller refunds fail'],
    docs: 'https://docs.payu.in/docs/test-integration',
  },
  phonepe: {
    pay: ['Card 4208 5851 9011 6667, expiry 06/2027, CVV 508, OTP 123456. Then choose Success', 'UPI: scan the QR code with a normal UPI app, open the link and choose Success'],
    docs: 'https://developer.phonepe.com/payment-gateway/uat-testing-go-live/uat-sandbox',
  },
  stripe: { pay: ['Card 4242 4242 4242 4242, any future expiry, any CVC'], docs: 'https://docs.stripe.com/testing' },
  adyen: {
    pay: ['Card 5555 5555 5555 4444, expiry 03/2030, CVC 737'],
    docs: 'https://docs.adyen.com/development-resources/test-cards-and-credentials/test-card-numbers',
  },
};
