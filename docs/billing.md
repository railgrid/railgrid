# Billing

Plans, limits and payment are not in the hub. They belong to **metering**
(contrib-metering), a platform service with its own workspace,
`root:railgrid:system:services:metering`. The hub does three things for it:

- gives every Organization an Account and an Entitlement on the default plan
  (`--metering-default-plan`, `free`), and never changes the plan afterwards;
- serves an Organization's billing to the console, as subresources of the
  Organization in the tenancy virtual workspace: `billing` (read, any
  member), `checkout` and `billingportal` (create, Organization admins);
- relays the payment provider's webhook, unauthenticated and unread, from
  `/services/billing/webhook` to metering.

Payment is Stripe, and all Stripe code is in metering. Without Stripe
configured everything else still works: plans limit, usage is counted, a
platform manager moves an Organization between plans under Management →
Metering. Only buying a plan is missing.

## How a purchase moves a plan

1. A Plan that is sold names a Stripe Price: `spec.subscription.priceID`.
   The console offers checkout only for a plan whose Price metering can read
   from Stripe.
2. An Organization admin picks the plan under Organization settings → Plan &
   billing. The hub asks metering for a Checkout session and sends the
   browser to Stripe.
3. Stripe tells metering about the subscription, through the hub's relay.
   Metering re-reads the subscription from Stripe and sets the Entitlement's
   `spec.plan`.
4. When the subscription ends, metering puts the Organization back on the
   default plan.

An event only makes metering re-read Stripe. A lost event is repaired by the
periodic resync (`--billing-resync-interval`, 6h by default).

## Stripe account setup

Do this once per Stripe mode: a sandbox for development, live mode for
production. Keys, Products, Prices and webhook endpoints never cross between
the two.

### 1. Product and price

*Product catalog → Add product*, name it `Team`, and give it one
**recurring**, flat-rate Price. Leave *Customer chooses price* off. Copy the
**Price** id (`price_…`), not the Product id.

`free` is never sold and gets no Product. A plan sold by hand (an
`enterprise` plan a manager assigns) gets no `priceID` either.

### 2. Customer portal

*Settings → Billing → Customer portal*: turn on cancelling a subscription and
updating the payment method, and save. Stripe refuses to open the portal
until this page has been saved once.

### 3. Restricted API key

*Developers → API keys → Create restricted key*, with **Custom
permissions**. Set these and leave everything else at *None*:

| Permission | Set to | Used for |
|---|---|---|
| Customers | Write | one Customer per Organization |
| Prices | Read | showing the price, checking it before checkout |
| Checkout Sessions | Write | starting a purchase |
| Customer portal | Write | *Manage billing* |
| Subscriptions | Read | reading which plan an Organization pays for |
| Meter events | Write | sending usage |

The key is `rk_test_…` in a sandbox and `rk_live_…` in live mode. A missing
permission can be added to the same key later and takes effect at once.

**Without Prices: Read every paid plan shows *Price unavailable* and
checkout stays disabled.** Metering logs it as `reading subscription price`
with a Stripe 403 that names the permission and links to the key's edit
page.

### 4. Webhook (not needed for local development)

*Developers → Webhooks → Add destination*: events from *Your account*,
payload style *Snapshot*, destination type *Webhook endpoint*, and these
events:

- `checkout.session.completed`
- `customer.subscription.created`
- `customer.subscription.updated`
- `customer.subscription.deleted`
- `invoice.paid`
- `invoice.payment_failed`

The endpoint URL is the platform's public address followed by
`/services/billing/webhook`. Copy the destination's signing secret
(`whsec_…`).

## Local development (Tilt)

Tilt runs metering when it finds a `contrib-metering` checkout beside this
repository (`--metering=DIR` to name another, `--metering=off` for none).
The checkout must be on a release with billing, v0.0.14 or later.

Billing is off until `.env` at the repository root (gitignored) has a key:

```sh
# The restricted key of a Stripe sandbox (step 3).
METERING_STRIPE_API_KEY=rk_test_...
# The Price that sells the team plan (step 1). Without it nothing can be bought.
METERING_STRIPE_TEAM_PRICE=price_...
```

Saving `.env` makes Tilt re-run `metering-init`, which writes the Price onto
the `team` plan, and restart `metering` with Stripe on. The development
plans are in `hack/dev/metering-plans.yaml`.

To check it:

- `metering` logs `subscription billing enabled` with `livemode: false`.
- Organization settings → Plan & billing shows Team with its price and a
  checkout button. *Price unavailable* means the key lacks Prices: Read.
- Pay with the test card `4242 4242 4242 4242`, any future expiry, any CVC.

### Getting the payment back to your machine

Stripe cannot call `localhost`, so there are two ways a payment reaches
metering:

- **Nothing installed.** Metering re-reads every subscription from Stripe
  once a minute. The Organization moves to Team within about a minute of
  paying.
- **With the Stripe CLI** (`brew install stripe/stripe-cli/stripe`). Tilt
  starts a `metering-stripe` resource that forwards the sandbox's events to
  the hub's relay, and metering verifies them with the CLI's signing secret.
  The plan changes within seconds, and the relay is exercised as well.
  Restart Tilt after installing the CLI. Outside Tilt it is
  `make metering-dev-stripe-listen`.

Set `METERING_STRIPE_WEBHOOK_SECRET` only to verify events signed with some
other secret, for example when a tunnel gives the sandbox a real endpoint.

The log line `backend ingest … has no CustomerRef` is expected while an
Organization has never opened checkout: usage is sent to Stripe per
Customer, and such an Organization has none yet.

## Production

The operator installs metering from `Platform.spec.metering`: the
contrib-metering image, the default plan, an optional database Secret, and
`billing` for Stripe. With `spec.metering` set it asks the hub for metering's
workspace, runs `metering init` there, runs the controller, the enforcement
webhook and the audit sink next to the hub, provisions the ledger database
from `spec.database`, and configures every kcp shard to call the webhook and
the audit sink. The hub needs nothing: it finds metering through the
ConfigMap `metering-endpoints` and the Secret `metering-admin` that init
writes, and `/services/billing` is already among the paths kcp forwards to
it. `spec.hub.meteringDefaultPlan` defaults to `spec.metering.defaultPlan`,
`spec.hub.freeOrgsPerUser` caps how many shared organizations a user may
administer on it, and `spec.hub.freeOrgMembers` caps distinct members
(including pending email invitations) in each shared organization on it
(3 by default; 0 disables the cap).

```yaml
spec:
  metering:
    image: ghcr.io/railgrid/contrib-metering:v0.0.14
    defaultPlan: free
    billing:
      # Keys apiKey (step 3) and webhookSecret (step 4).
      secretRef: {name: metering-stripe}
      returnURL: https://console.example.com/
```

Without `billing`, metering runs with `--backend=noop --billing=off`: plans
limit and usage is counted, nothing is sold. With it, the controller runs
`--backend=stripe --billing=stripe` with `STRIPE_API_KEY` and
`STRIPE_WEBHOOK_SECRET` from the Secret, and the webhook destination (step 4)
is `spec.apiURL` followed by `/services/billing/webhook`.

The Plans and MeteringConfigs are the administrator's: apply them into
metering's workspace (`status.metering.workspacePath`) with the kubeconfig in
`status.metering.kubeconfigSecretRef`. `hack/dev/metering-plans.yaml` is the
development set and a template. The Price goes on the Plan object of that
environment (`spec.subscription.priceID`).

A custom add-on (PlatformAddon `spec.custom`) reports its usage like a
first-party one, but its API group is not one the operator meters. Name it in
`spec.metering.additionalGroups` so that its creates and deletes reach the
enforcement webhook, where its MeteringConfigs apply the Plans' Hard limits,
and its requests count towards `request_cost_rpm`. Changing the list rolls the
kcp shards. A meter shows on an Organization's billing page only once its
Plan has a limit for it.

The controller ignores events of the other Stripe mode, so a sandbox payment
cannot change a production Organization.

## Troubleshooting

| Symptom | Cause |
|---|---|
| Checkout answers "this metering deployment does not sell plans" | Metering runs with `--billing=off`: no key configured. |
| *Price unavailable* on a paid plan | The key lacks Prices: Read, the Price is inactive, metered or customer-adjustable, or it belongs to the other mode. |
| Paid, but still on Free | No event arrived and the resync has not run yet. Check the `metering` log for `webhook`; in production check the destination's deliveries in Stripe. |
| Webhook deliveries are refused by metering | The signing secret is not the destination's. |
| Webhook deliveries fail with 503 | Metering is unreachable from the hub, or is not serving billing. Stripe retries. |
| A second free Organization is refused | `--free-orgs-per-user` (1 by default): a user gets that many Organizations on the default plan. Move one to a paid plan, or raise `User.spec.quota.freeOrganizations`. |
| Adding a 4th member to a free Organization returns 409 | `--free-org-members` / `spec.hub.freeOrgMembers` (3 by default; 0 disables): shared Organizations on the default plan are capped at that many distinct users (including pending email invitations). Remove a member, upgrade the Organization to a paid plan, or raise the flag/field. |
