# Disputes

A dispute (chargeback) starts when a customer asks their bank to take a payment back. You have a few
days to send evidence. If you do not answer in time, you lose the money.

PayMesh shows every dispute under **Disputes**, reminds you 7, 3 and 1 days before the deadline
([alerts](alerts.md)), and sends your answer to the provider where the provider has an API for it. The
customer's bank decides, not PayMesh.

## What works with which provider

| Provider | Send evidence | Accept | Found without a webhook |
|---|---|---|---|
| Stripe | Yes (an appeal only in the Stripe Dashboard) | Yes | Yes, every 6 hours |
| Razorpay | Yes, with at least one file | Yes | Yes, every 6 hours |
| Cashfree | Yes, with at least one file | Yes | No |
| Adyen | In the Customer Area: Risk & disputes > Disputes | There too | No |
| PayU, PhonePe | In the provider's dashboard | There too | PayMesh does not show these disputes |
| Sandbox | Simulated | Yes | No |

Subscribe to the dispute webhooks listed in the provider's README in any case: they arrive at once.

None of this has been tested with a real provider account yet. Check your first answer in the
provider's dashboard, well before the deadline.

## Answer in the dashboard

Open the dispute. Owners, admins, finance and support users can answer.

- **Contest it:** write what was sold and how it was delivered, add files (PDF, PNG or JPEG, up to
  4 MiB each), and choose what each file shows. **Save draft** sends nothing. **Send to provider** is
  final: you can add more only if the provider asks for it, and then the dispute needs a response again.
- **Accept it:** you give up the money. This cannot be undone.
- **Providers without an API:** answer in the provider's dashboard, then choose **I answered it there**.
  PayMesh sends nothing; it only stops the reminders.

Never put card numbers in evidence. PayMesh refuses text that contains one, but it cannot read your files.

## Answer over the API

Upload the files, then send the evidence. The dispute's `answer` object says what the provider takes.

```bash
curl https://pay.example.com/v1/admin/files \
  -H "Authorization: Bearer $KEY" -F purpose=dispute_evidence -F file=@delivery.pdf

curl https://pay.example.com/v1/disputes/dsp_.../evidence \
  -H "Authorization: Bearer $KEY" -H "Idempotency-Key: $(uuidgen)" \
  -H "Content-Type: application/json" \
  -d '{"explanation": "Delivered on 2 December, signed by the customer.",
       "file_ids": ["file_..."], "file_types": {"file_...": "shipping"}, "submit": true}'
```

- Without `submit` the evidence is saved as a draft.
- File types: `receipt`, `shipping`, `service`, `activity_log`, `customer_communication`, `refund`,
  `refund_policy`, `cancellation`, `terms`, `explanation`, `withdrawal`, `duplicate`, `other`.
  `answer.file_types` lists those the provider takes.
- `POST /v1/disputes/{id}/accept` accepts the dispute.
- `capability_not_supported`: the provider takes no answer over an API. Answer in its dashboard, then
  send `{"handled_externally": true}` to the same endpoint.
- Each file is sent to the provider while the request waits. Allow 100 seconds.

## When the provider does not confirm

If the connection breaks while an answer is sent, PayMesh cannot know whether it arrived. The request
ends with `provider_timeout`, the dispute shows that the answer is not confirmed, and no second answer
is accepted. PayMesh then asks the provider: if the dispute still needs a response, you can send
again. If the deadline is close, look in the provider's dashboard.
