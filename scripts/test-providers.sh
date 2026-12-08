#!/bin/sh
# Tests the payment providers with the keys of your own TEST accounts.
#   sh scripts/test-providers.sh            first run: creates .env.providers for you to fill in
#   sh scripts/test-providers.sh            every provider that has keys
#   sh scripts/test-providers.sh stripe     one provider
# .env.providers is ignored by git. Live (production) keys are refused.
cd "$(dirname "$0")/.." || exit 1
file=.env.providers

if [ ! -f "$file" ]; then
  (umask 077 && cat > "$file") <<'KEYS'
# Keys of your provider TEST accounts. Fill in the providers you use and leave the rest empty.

# Razorpay: dashboard, Test mode, Account & Settings > API Keys
PAYMESH_RAZORPAY_KEY_ID=''
PAYMESH_RAZORPAY_KEY_SECRET=''

# Cashfree: dashboard, Switch to Test, Developers > API Keys
PAYMESH_CASHFREE_CLIENT_ID=''
PAYMESH_CASHFREE_CLIENT_SECRET=''

# PayU: dashboard, Test Mode, Developer > API Keys
PAYMESH_PAYU_MERCHANT_KEY=''
PAYMESH_PAYU_MERCHANT_SALT=''

# PhonePe: business.phonepe.com, Developer Settings (test / UAT credentials)
PAYMESH_PHONEPE_CLIENT_ID=''
PAYMESH_PHONEPE_CLIENT_VERSION='1'
PAYMESH_PHONEPE_CLIENT_SECRET=''

# Stripe: dashboard, test mode or a sandbox, Developers > API keys
PAYMESH_STRIPE_PUBLISHABLE_KEY=''
PAYMESH_STRIPE_SECRET_KEY=''

# Adyen: ca-test.adyen.com, Developers > API credentials
PAYMESH_ADYEN_API_KEY=''
PAYMESH_ADYEN_CLIENT_KEY=''
PAYMESH_ADYEN_MERCHANT_ACCOUNT=''
KEYS
  echo "Created $file. Put your test keys in it and run this script again."
  exit 0
fi

# These tests receive no webhooks, so the webhook secrets can be anything.
zeros=0000000000000000000000000000000000000000000000000000000000000000
PAYMESH_RAZORPAY_WEBHOOK_SECRET=unused_secret PAYMESH_STRIPE_WEBHOOK_SECRET=whsec_unused_secret PAYMESH_ADYEN_HMAC_KEY=$zeros
PAYMESH_PHONEPE_WEBHOOK_USERNAME=unused PAYMESH_PHONEPE_WEBHOOK_PASSWORD=unused_secret
set -a
. "./$file"
PAYMESH_ADAPTER_LIVE_TEST=1 PAYMESH_ADAPTER_ENV=test
set +a
export PAYMESH_RAZORPAY_WEBHOOK_SECRET PAYMESH_STRIPE_WEBHOOK_SECRET PAYMESH_ADYEN_HMAC_KEY PAYMESH_PHONEPE_WEBHOOK_USERNAME PAYMESH_PHONEPE_WEBHOOK_PASSWORD

failed=0 ran=0
check() { # provider, its secret key
  if [ -z "$2" ]; then
    echo "SKIPPED  $1: no keys in $file"
    return
  fi
  ran=1
  tests='^(TestLive|TestLiveCharge|TestLiveDisputes|TestLiveMandates)$'
  eval "paid=\${PAYMESH_$(echo "$1" | tr a-z A-Z)_PAID_AMOUNT:-}"
  [ -n "$paid" ] && tests='^(TestLive|TestLiveCharge|TestLiveDisputes|TestLiveMandates|TestLivePaid)$'
  if out=$(go test "./adapters/$1" -count=1 -v -run "$tests" 2>&1); then
    echo "PASSED   $1"
  else
    echo "FAILED   $1"
    failed=1
  fi
  echo "$out" | grep -E '^ +--- |^ +[a-z_]+\.go:[0-9]+:|^--- FAIL' | sed 's/^/         /'
}
for p in ${1:-razorpay cashfree payu phonepe stripe adyen}; do
  case $p in
    razorpay) check razorpay "$PAYMESH_RAZORPAY_KEY_SECRET" ;;
    cashfree) check cashfree "$PAYMESH_CASHFREE_CLIENT_SECRET" ;;
    payu) check payu "$PAYMESH_PAYU_MERCHANT_SALT" ;;
    phonepe) check phonepe "$PAYMESH_PHONEPE_CLIENT_SECRET" ;;
    stripe) check stripe "$PAYMESH_STRIPE_SECRET_KEY" ;;
    adyen) check adyen "$PAYMESH_ADYEN_API_KEY" ;;
    *) echo "unknown provider: $p"; exit 2 ;;
  esac
done
[ $ran = 1 ] || echo "No keys yet: fill in $file."
exit $failed
