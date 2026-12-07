# Rotating the secret pepper

`PAYMESH_SECRET_PEPPER` is a deployment secret outside the database. It keys the API key
verifiers, the dashboard password hashes, the blocklist hashes of e-mail addresses, phone
numbers and UPI addresses, the velocity counters of risk rules and the tokens in payment page
links. Replace it on a schedule you set, when someone with access to it leaves, or at once when
it leaked ([below](#when-the-pepper-leaked)).

A rotation sets the new pepper as `PAYMESH_SECRET_PEPPER` and the old one as
`PAYMESH_SECRET_PEPPER_PREVIOUS`. PayMesh then accepts values keyed by either and re-keys stored
ones when they are used. `paymesh keys pepper-status` shows what still depends on the old pepper.

| Keyed by the pepper | While the previous pepper is set | After it is removed |
|---|---|---|
| API keys | Authenticate, and move to the new pepper at their first use | Keys not used since the rotation stop working |
| Dashboard passwords | Verify, and move at the next sign-in or re-authentication | Users who have not signed in since need a password reset |
| Blocklist entries (e-mail, phone, UPI address) | Match, and move when a payment matches them or the value is added again | Entries that did not match since no longer block |
| Velocity counters | Rules count events recorded under both | Events from before the rotation no longer count |
| Payment page links (`/checkout/pay/...`) | Work; new links use the new pepper | Links sent before the rotation answer `404` |
| Simulator pages (sandbox) | Open forms still submit | Forms opened before the rotation must be reloaded |

CSRF tokens use the new pepper at once: the dashboard refreshes its token by itself, so signed-in
users notice nothing. Sign-in attempts for unknown addresses are recorded in the audit log under
a hash of the address that changes with the pepper, so they do not correlate across a rotation.

## Procedure

1. Run `paymesh keys pepper-status`. It must say `no rotation in progress` with `0` in the
   `unknown` column. If it does not, start this release once without
   `PAYMESH_SECRET_PEPPER_PREVIOUS`: startup records which pepper keys existing values, which is
   only possible outside a rotation.
2. Generate the new pepper (`openssl rand -base64 32`) and store both peppers in your secret
   store, separately from database backups.
3. Roll out the change. A replica that knows only one of the two peppers refuses what the other
   keyed, so choose one:
   - **Restart all api and worker replicas together** with `PAYMESH_SECRET_PEPPER` set to the new
     value and `PAYMESH_SECRET_PEPPER_PREVIOUS` to the old one. Short interruption.
   - **Rolling restarts, in two steps.** First set `PAYMESH_SECRET_PEPPER_PREVIOUS` to the *new*
     value while `PAYMESH_SECRET_PEPPER` keeps the old one, and roll it out to every replica:
     they now accept both. Then swap the two values and roll out again. During the second
     rollout a value may move back and forth between the peppers; both are accepted everywhere,
     and it settles when the rollout ends.
4. Move what is left. `paymesh keys pepper-status` lists it, and `paymesh doctor` warns while the
   previous pepper is set:
   - API keys: ask integrations to make a request, or roll keys that stay unused
     (`POST /v1/admin/api_keys/{id}/roll`). Delete keys nobody needs.
   - Passwords: ask users to sign in. The `n/a` column counts older hashes that are not keyed
     by a pepper yet; they move at the next sign-in too and do not block the rotation.
   - Blocklist entries that never match stay on the previous pepper. Add those values again from
     your own records, or delete the entries you no longer need.
5. Wait at least 24 hours (the longest window a velocity rule can use) and until payments created
   before the rotation are final (they expire after 15 or 30 minutes by default; a tenant can set
   longer times).
6. When `paymesh keys pepper-status --check` exits with `0`, remove
   `PAYMESH_SECRET_PEPPER_PREVIOUS` and restart (a rolling restart is fine). Keep the old pepper
   in the secret store for as long as you keep database backups taken before the end of the
   rotation: when you restore one, set it as `PAYMESH_SECRET_PEPPER_PREVIOUS` again.

The exit status makes the last step easy to script:

```sh
if paymesh keys pepper-status --check; then echo "the previous pepper can be removed"; fi
```

With Docker Compose, set both variables in `deploy/compose/.env` and run `docker compose up -d`.
With Helm, put the old pepper in the Secret as `secret-pepper-previous` (or set
`secrets.secretPepperPrevious`) next to the new `secret-pepper`, and restart the pods.

## When the pepper leaked

With a copy of the database, a leaked pepper lets an attacker test password guesses offline. On
its own it lets them compute the tokens of payment pages (whose payment ids they would also
need). Rotating is not enough, because the old pepper stays valid while it is configured:

1. Restart every replica together with the new pepper and the old one as
   `PAYMESH_SECRET_PEPPER_PREVIOUS`, so integrations keep working while you replace their keys.
2. Roll every API key with an immediate expiry (`POST /v1/admin/api_keys/{id}/roll`, see the
   [API key leak runbook](runbooks/api-key-leak.md)) and have every dashboard user choose a
   new password (`paymesh users password-reset-link` creates a link when e-mail is off). API keys cannot be recovered from a database copy even with the pepper, but the
   pepper is usually stored next to other secrets that may have leaked with it.
3. Remove `PAYMESH_SECRET_PEPPER_PREVIOUS` the same day, without waiting for
   `paymesh keys pepper-status --check`. Payment links sent before and blocklist entries that did
   not match since stop working; add the important blocklist values again.
4. If the database may have leaked too, treat the master key as exposed as well and rotate it
   ([threat model](../security/threat-model.md), "Key hierarchy and rotation").
