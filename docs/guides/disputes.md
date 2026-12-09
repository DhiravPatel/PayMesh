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
| Adyen | Yes, documents only, with a [defence reason](#adyen-defence-reasons) | Yes | No |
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

## Adyen: defence reasons

Adyen takes no text, only documents, and each defence needs a reason from Adyen's list for that
dispute. The dashboard shows the reasons and the documents each one asks for. Over the API:

```bash
curl https://pay.example.com/v1/disputes/dsp_.../defense_reasons -H "Authorization: Bearer $KEY"

curl https://pay.example.com/v1/disputes/dsp_.../evidence \
  -H "Authorization: Bearer $KEY" -H "Idempotency-Key: $(uuidgen)" \
  -H "Content-Type: application/json" \
  -d '{"defense_reason": "GoodsOrServicesProvided", "file_ids": ["file_..."],
       "document_types": {"file_...": "TIDorInvoice"}, "submit": true}'
```

- `document_types` gives each file one of the reason's document types.
- A document whose `requirement` is `required` or `one_or_more` must be sent. The exceptions are a
  document that Adyen marks `available` and a reason that is `satisfied`.
- `required` and `optional` documents take one file each. `one_or_more` documents take several.
- Files must be PDF (at most 2 MB), JPEG or TIFF (at most 10 MB). Some card schemes take less, and
  then Adyen refuses the file.
- PayMesh checks all of this before sending anything.
- Adyen's API key needs the role **API dispute management**. Without it, every answer ends with
  `credentials_invalid`.
- Adyen cannot be asked for a dispute's status. Its webhooks report the outcome, so subscribe to all
  dispute events. Turn on "Include the originalReference for CHARGEBACK_REVERSED events" in the
  Customer Area.

## When the provider does not confirm

If the connection breaks while an answer is sent, PayMesh cannot know whether it arrived. The request
ends with `provider_timeout`, the dispute shows that the answer is not confirmed, and no second answer
is accepted. PayMesh then asks the provider: if the dispute still needs a response, you can send
again. If the deadline is close, look in the provider's dashboard.

Adyen cannot be asked. After five minutes you can send the same answer again. If the first one
arrived, Adyen answers "already defended" and PayMesh records the answer as sent.
