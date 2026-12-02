# Recurso — Competitive Landscape

> Where we win, where we don't, and how we talk about it. Honesty here keeps us
> from over-claiming (see `BRAND.md`). Update as the market moves.
>
> Last refreshed: 2026-12-02 from a web scan. Competitor prices come mostly
> from third-party trackers and often conflict — check the vendor's own
> pricing page before quoting a number publicly.

## The one-line positioning

Most billing tools bolt accounting on as an export. Recurso is **accounting-first
billing** — the ledger is the source of truth, not a downstream sync. That's the
axis we compete on.

## What changed in 2026

- **Payment processors bought the usage-billing leaders.** Stripe closed its
  acquisition of Metronome on 2026-01-14 and is folding it into Stripe Billing.
  Adyen agreed to buy Orb for $335M in June 2026. Usage metering is now table
  stakes owned by Stripe and Adyen, so "better metering" is not a credible lead
  message for us.
- **Processor independence became a differentiator.** Recurso has no payments
  business; customers bring their own Stripe, Razorpay or GoCardless keys and
  can self-host. "Your billing shouldn't belong to your payment processor" is
  timely.
- **Everyone pitches AI/agent pricing.** Chargebee added credit, action and
  outcome pricing and an MCP server (beta May 2026). New entrants (Flexprice,
  Autumn, Paid.ai, Kong + OpenMeter) target AI startups. Our MCP server is no
  longer unique — treat it as parity, not a headline.
- **Stripe moved Revenue Recognition to subscription plans** (accounts that
  didn't pick a plan by August 2026 were turned off). Accounting on Stripe
  remains a paid add-on.

## Stripe Billing (now including Metronome)

- **Their strengths:** ubiquitous, superb payments, huge ecosystem, trusted
  brand, great docs; with Metronome, the default for high-volume AI usage
  billing (OpenAI, Anthropic and others are Metronome customers).
- **Their gaps:** billing is payments-first and collects only through Stripe;
  revenue recognition is a separately priced add-on, not a double-entry ledger
  at the core. Reconciliation is your problem.
- **We win on:** an auditable ledger where every number ties out; month-end
  close as a first-class artifact; open source and self-hostable; processor
  independence.
- **We're weaker on:** payments breadth, brand trust, ecosystem, and now
  metering scale.
- **How we say it:** "Stripe moves the money; Recurso proves the books." Never
  disparage — we integrate with Stripe.

## Orb (now part of Adyen)

- **Strengths:** excellent usage metering at very high volume; enterprise AI
  and API customers. Reportedly moved to self-serve credit-based pricing in
  October 2026.
- **Gaps:** hosted and proprietary; metering-first, lighter on double-entry
  accounting, revrec close and statutory tax; now owned by a payment processor.
- **We win on:** metering *plus* the accounting spine and statutory compliance
  (GST/VAT/US) in one system; self-hosting; processor independence.
- **Weaker on:** raw metering throughput at the very top end (a resilience +
  load-test priority — see REMEDIATION.md M4).

## Chargebee

- **Strengths:** mature subscription management, wide integrations, established
  in mid-market (~6,500 customers reported). Named a Leader in Gartner's 2026
  Magic Quadrant for Recurring Billing. Strong AI-pricing story and an MCP
  server. Pricing reportedly changed in October 2026 to a percentage of
  invoicing (~0.65–0.8%); unconfirmed.
- **Gaps:** accounting is integration-driven; correctness is trust-me, not
  prove-it; proprietary, no self-host.
- **We win on:** built-in reconciliation and the invariant/ledger guarantees;
  API-first developer experience; self-hosting; price (planned Cloud pricing is
  capped at $99/month).
- **Weaker on:** breadth of billing edge cases accumulated over years, brand,
  analyst recognition.

## Lago

- **Strengths:** open-source billing, developer-friendly, strong usage billing,
  known AI customers (Mistral, Groq). Working on French e-invoicing.
- **Gaps:** accounting depth, revrec, and multi-market statutory tax are less
  developed. AGPLv3 rather than permissive. Cloud pricing reportedly
  quote-only with a high annual minimum.
- **We win on:** the accounting-first ledger, reconciliation guarantees,
  compliance breadth, MIT license — the "beat Lago" program is explicitly about
  matching its metering while exceeding it on correctness and compliance.
- **Weaker on:** community size and maturity.

## New AI-billing entrants

- **Flexprice** — open source, built for AI/API/agent pricing; paid plans from
  about $99/month.
- **Autumn** — open-source layer on top of Stripe for early-stage AI apps.
- **Paid.ai** — billing per agent task or outcome, with model-cost margin
  tracking; raised $33M.
- **Kong + OpenMeter** — Kong bought OpenMeter (Apache 2.0) in 2025; metering
  that pairs with a separate invoicing tool.
- **Our angle:** they lead with AI pricing models; we lead with books that
  close. Win the AI startup that has a finance person.

## RevenueCat

- **Strengths:** the default for mobile-app subscription entitlements; excellent
  at app-store billing.
- **Gaps:** entitlement-focused, not a general billing + accounting engine; no
  ledger.
- **We win on:** being a full billing/accounting engine (we even import from
  them); web billing, invoicing, tax, revrec.
- **Weaker on:** native app-store billing depth.

## Kill Bill

- **Strengths:** mature, battle-tested, Apache-2.0, long production record.
- **Gaps:** heavier Java/OSGi platform; tax and localization left to plugins.
- **We win on:** a modern single Go service, one-command deploy, India-native
  compliance.

## Where Recurso is genuinely weaker (say it honestly)

- No paying customers, case studies or analyst coverage yet — the biggest gap
  by far. Billing is a trust purchase.
- Payments breadth and brand trust vs Stripe.
- Metering throughput at extreme scale vs Stripe/Metronome and Orb (until the
  resilience + load work lands).
- Ecosystem/integration count vs the incumbents.
- Operational maturity — the current frontier is proving resilience and
  continuous quality, not adding features.

## How we communicate differences

- Lead with the provable claim (the ledger ties out) and processor
  independence, not a feature checklist or metering.
- Never say "better than X" — show the artifact (a balanced close pack, a
  zero-discrepancy reconciliation) and let it speak.
- Integrate, don't attack — we import from Stripe/Chargebee/RevenueCat; they're
  migration sources, not just rivals.
- On price, say Cloud is free in preview and quote the planned cap; never
  imply metered billing is live.

## Sources (2026-12-02 scan)

- Stripe + Metronome: [Stripe blog](https://stripe.com/blog/metronome-stripe-building-the-future-of-billing),
  [PYMNTS (close)](https://www.pymnts.com/acquisitions/2026/stripe-completes-purchase-of-billing-firm-metronome/)
- Adyen + Orb: [FinTech Global](https://fintech.global/2026/06/15/adyens-335m-orb-deal-reshapes-enterprise-billing/),
  [PricingSaaS (Orb pricing)](https://pricingsaas.com/companies/withorb/diffs/2026W43)
- Chargebee: [SaaStr](https://www.saastr.com/saastr-ai-app-of-the-week-chargebee-the-billing-system-behind-how-gorgias-coderabbit-lambda-and-zapier-price-ai/),
  [Gartner MQ report](https://techintelpro.com/news/ai/agentic-ai/chargebee-named-a-leader-in-2026-gartner-magic-quadrant-for-recurring-billing-applications),
  [pricing](https://aibizhub.io/articles/chargebee-pricing/)
- Lago: [changelog](https://doc.getlago.com/changelog),
  [2026 comparison](https://aliteq.com/usage-based-billing-ai-app-2026)
- Stripe Revenue Recognition: [Stripe support](https://support.stripe.com/questions/august-2025-subscription-pricing-updates-for-revenue-recognition)
- New entrants: [Stigg (OpenMeter)](https://www.stigg.io/blog-posts/openmeter-alternatives),
  [Fungies (agent billing)](https://fungies.io/monetize-ai-agents-2026-billing-models/)

## Related

- `PRODUCT.md` — the mission this positioning serves
- `WEBSITE.md` — how this shows up in marketing
- `BRAND.md` — the no-hype constraint
- recurso-website `lib/competitors-data.js` — the public /vs pages
