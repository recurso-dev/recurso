import { useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import OnboardingChecklist from "../components/onboarding/OnboardingChecklist";
import { useAuth } from "../auth/AuthProvider";
import { Link, useNavigate } from "react-router";
import { AreaChart, DonutChart } from "@tremor/react";
import {
  DollarSign,
  Users,
  TrendingDown,
  RotateCcw,
  BarChart3,
  Plus,
  FileQuestion,
  CheckCircle2,
  Activity,
  Scale,
  CreditCard,
  ArrowRight,
} from "lucide-react";

import { endpoints } from "../lib/api";
import { makeChartTooltip, chartDefaults } from "@/components/charts/ChartTooltip";
import {
  cn,
  formatCurrency,
  formatCurrencyHeadline,
  formatDate,
  formatDateTime,
  fromMinorUnits,
} from "@/lib/utils";
import { Money } from "@/components/ui/money";
import { humanizeFailure } from "@/lib/failureLabels";
import { PageHeader } from "@/components/patterns/PageHeader";
import { ErrorState } from "@/components/patterns/ErrorState";
import { StatCard } from "@/components/patterns/StatCard";
import { CardGridSkeleton, Skeleton } from "@/components/patterns/LoadingSkeleton";
import { EmptyState } from "@/components/patterns/EmptyState";
import { MotionStagger } from "@/components/patterns/MotionReveal";
import { Card, CardHeader, CardTitle, CardContent } from "@/components/ui/card";
import { StatusBadge } from "@/components/ui/status-badge";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";

// Revenue axis/tooltip share one formatter so both read identically. Values are
// already in major units, so this is a plain thousands-grouped integer.
const revenueFormatter = (v) =>
  new Intl.NumberFormat("en-US", { maximumFractionDigits: 0 }).format(v);
const revenueTooltip = makeChartTooltip(revenueFormatter);
// Donut hover shows a subscription count, not money.
const subMixTooltip = makeChartTooltip((v) => `${v.toLocaleString()} subscriptions`);

// Map an invoice status to a Badge variant.
// Subscription-mix donut: current (non-canceled) statuses, healthiest first.
// Tremor color names must stay in the Tailwind safelist; the hex twins drive
// the custom legend swatches so donut and legend agree exactly.
const SUB_STATUS = [
  { key: "active", label: "Active", color: "emerald", hex: "#10b981" },
  { key: "trialing", label: "Trialing", color: "blue", hex: "#3b82f6" },
  { key: "past_due", label: "Past due", color: "amber", hex: "#f59e0b" },
  { key: "paused", label: "Paused", color: "zinc", hex: "#a1a1aa" },
];

// AR aging bands, oldest-money-is-reddest. Labels/colors for the receivables
// widget; hex is inline (not a Tailwind class) so arbitrary bucket hues are ok.
const AGING_BANDS = [
  { key: "current", label: "Current", hex: "#10b981" },
  { key: "1-30", label: "1–30 days", hex: "#f59e0b" },
  { key: "31-60", label: "31–60 days", hex: "#f97316" },
  { key: "61-90", label: "61–90 days", hex: "#ef4444" },
  { key: "90+", label: "90+ days", hex: "#dc2626" },
];

export default function Dashboard() {
  const navigate = useNavigate();
  const auth = useAuth();

  // One aggregate query for the whole overview. Each endpoint catches to null so
  // Promise.all never rejects — a single failed tile degrades rather than
  // blanking the page. But if the core reads ALL fail (a real outage, not a
  // genuinely empty tenant), we surface a page-level error instead of a
  // dashboard of zeros that reads as a healthy, empty business — `null` means
  // the fetch failed, `[]` means it succeeded with no rows.
  const { data, isLoading: loading, refetch } = useQuery({
    queryKey: ["dashboard-overview"],
    queryFn: async () => {
      const [subsRes, invRes, custRes, mrrRes, recRes, dispRes, churnRes, agingRes, eventsRes, wfRes] =
        await Promise.all([
          endpoints.getSubscriptions({ limit: 1000 }).catch(() => null),
          endpoints.getInvoices({ limit: 1000 }).catch(() => null),
          endpoints.getCustomers({ limit: 1000 }).catch(() => null),
          endpoints.getMRR().catch(() => null),
          endpoints.getDunningRecovered().catch(() => null),
          endpoints.getDisputes("open").catch(() => null),
          endpoints.getChurnAlerts().catch(() => null),
          endpoints.getInvoiceAging().catch(() => null),
          endpoints.getEvents({ limit: 8 }).catch(() => null),
          // Trailing-month MRR movement (starting → ending) — the honest
          // source for the MRR card's delta.
          endpoints.getMRRWaterfall().catch(() => null),
        ]);
      const names = {};
      (custRes?.data?.data || []).forEach((c) => {
        names[c.id] = c.name;
      });
      // Recovered revenue, normalized server-side into the tenant's reporting
      // currency (reporting_total / reporting_currency). Summing the raw
      // per-currency map would add ₹ and $ minor units together.
      const rec = recRes?.data?.data ?? recRes?.data;
      return {
        // A systemic failure: every core read failed (not one empty tenant).
        loadFailed: [subsRes, invRes, custRes, mrrRes].every((r) => r === null),
        subscriptions: subsRes?.data?.data || [],
        invoices: invRes?.data?.data || [],
        customerNames: names,
        // MRR endpoint may return { mrr } or { data: { mrr } }; null => unavailable.
        mrr: (mrrRes?.data?.mrr ?? mrrRes?.data?.data?.mrr) ?? null,
        // ...alongside the reporting currency the figure is denominated in, so
        // the hero metric isn't mislabeled for a non-USD tenant.
        mrrCurrency:
          mrrRes?.data?.reporting_currency ?? mrrRes?.data?.data?.reporting_currency ?? "USD",
        recovered: rec?.reporting_total ?? null,
        recoveredCurrency: rec?.reporting_currency || "USD",
        openDisputes: dispRes ? (dispRes?.data?.data || []).length : null,
        disputesFailed: dispRes === null,
        churnAlerts: churnRes ? (churnRes?.data?.data || []).length : null,
        churnFailed: churnRes === null,
        // Receivables aging, already normalized server-side into the reporting
        // currency (so buckets are summable, unlike raw per-invoice amounts).
        aging: agingRes?.data?.data ?? agingRes?.data ?? null,
        // Latest business events for the activity feed; null = unavailable.
        events: eventsRes?.data?.data || [],
        mrrWaterfall: wfRes?.data?.data ?? null,
      };
    },
  });
  // Ledger reconciliation is computed per request and can be heavy (it scans the
  // ledger), so it runs on its own cadence — cached 5 minutes — rather than
  // blocking the overview or re-running on every navigation. Best-effort: on
  // failure it simply doesn't contribute a tile.
  const {
    data: reconDiscrepancies = 0,
    isLoading: reconLoading,
    isError: reconFailed,
  } = useQuery({
    queryKey: ["dashboard-reconciliation"],
    queryFn: async () => {
      const res = await endpoints.runReconciliation();
      return (res.data?.data?.total_discrepancies ?? res.data?.total_discrepancies) ?? 0;
    },
    staleTime: 5 * 60 * 1000,
    retry: false,
  });

  // Collections funnel + the top of the recovery queue — the honest "failed
  // payments needing attention" signal: an invoice goes past-due when its
  // payment fails and enters dunning, so past-due-in-recovery IS the unresolved
  // failed-payment surface (a raw failed-attempts count is all-time and
  // dishonest — see the audit). Its own light query so the attention surface
  // renders without waiting for the heavy overview fetch; each source degrades
  // independently so a failed fetch never shows a false "all clear".
  const { data: collections, isLoading: collectionsLoading } = useQuery({
    queryKey: ["dashboard-collections"],
    queryFn: async () => {
      const [funnelRes, queueRes] = await Promise.all([
        endpoints.getCollectionsFunnel().catch(() => null),
        endpoints.getCollectionsQueue({ status: "past_due", per_page: 5 }).catch(() => null),
      ]);
      return {
        funnel: funnelRes?.data?.data ?? null,
        queue: queueRes?.data?.data ?? null,
        queueTotal: queueRes?.data?.meta?.total ?? null,
        failed: funnelRes === null && queueRes === null,
      };
    },
    staleTime: 60 * 1000,
  });

  // Stable references (only change when the query result does) so the derived
  // useMemos below don't recompute every render.
  const subscriptions = useMemo(() => data?.subscriptions ?? [], [data]);
  const invoices = useMemo(() => data?.invoices ?? [], [data]);
  const customerNames = data?.customerNames ?? {};
  const mrr = data?.mrr ?? null;
  const mrrCurrency = data?.mrrCurrency ?? "USD";
  const recovered = data?.recovered ?? null;
  const recoveredCurrency = data?.recoveredCurrency ?? "USD";
  const openDisputes = data?.openDisputes ?? 0;
  const churnAlerts = data?.churnAlerts ?? 0;
  const loadFailed = data?.loadFailed ?? false;

  const activeSubs = useMemo(
    () => subscriptions.filter((s) => s.status === "active").length,
    [subscriptions]
  );

  // Churn rate = canceled / (active + canceled). Derived from real data only.
  const churnRate = useMemo(() => {
    const canceled = subscriptions.filter((s) => s.status === "canceled").length;
    const denom = activeSubs + canceled;
    if (denom === 0) return null;
    return (canceled / denom) * 100;
  }, [subscriptions, activeSubs]);

  // Failed payments in recovery, from the Collections funnel/queue (the honest
  // current-unresolved signal, FX-normalized).
  const funnel = collections?.funnel ?? null;
  const pastDueCount = funnel?.past_due?.count ?? 0;
  const atRiskAmount = funnel?.past_due?.amount ?? null;
  const collectionsCurrency = funnel?.reporting_currency || "USD";
  const fxExcluded = funnel?.fx_excluded_currencies ?? [];
  const failingInvoices = collections?.queue ?? [];
  // Authoritative total = the funnel count; fall back to the queue's own total
  // if only the funnel failed. This is the honest "how many need attention".
  const failingCount = pastDueCount || collections?.queueTotal || 0;
  const collectionsFailed = collections?.failed ?? false;

  // Attention gating. The payments card and the recon/dispute/churn tiles each
  // render from their own settled source (progressive); "all clear" shows ONLY
  // when every source has settled with nothing to do (never while one failed).
  const showPaymentsCard = collectionsLoading || failingCount > 0 || collectionsFailed;
  const allClear =
    !loading &&
    !collectionsLoading &&
    !reconLoading &&
    !collectionsFailed &&
    !reconFailed &&
    !(data?.disputesFailed ?? false) &&
    !(data?.churnFailed ?? false) &&
    failingCount === 0 &&
    reconDiscrepancies === 0 &&
    openDisputes === 0 &&
    churnAlerts === 0;

  // Revenue-over-time, one series per currency: different currencies cannot be
  // summed into one line without FX, so each gets its own (₹ and $ don't add).
  // Windowed to the trailing 90 days — a year of daily bars is unreadable.
  // Currencies are ordered by window total so [0] is the dominant one.
  const { revenueSeries, revenueCurrencies } = useMemo(() => {
    const cutoff = new Date();
    cutoff.setDate(cutoff.getDate() - 90);
    const byDay = {};
    const totals = {};
    invoices.forEach((inv) => {
      if (!inv.created_at || new Date(inv.created_at) < cutoff) return;
      const key = new Date(inv.created_at).toISOString().slice(0, 10);
      const cur = (inv.currency || "USD").toUpperCase();
      totals[cur] = (totals[cur] || 0) + (inv.total || 0);
      byDay[key] = byDay[key] || {};
      byDay[key][cur] = (byDay[key][cur] || 0) + (inv.total || 0);
    });
    const curs = Object.keys(totals).sort((a, b) => totals[b] - totals[a]);
    const series = Object.keys(byDay)
      .sort()
      .map((day) => {
        const row = { date: formatDate(day, { month: "short", day: "numeric" }) };
        curs.forEach((c) => {
          row[c] = fromMinorUnits(byDay[day][c] || 0, c);
        });
        return row;
      });
    return { revenueSeries: series, revenueCurrencies: curs };
  }, [invoices]);

  // One currency at a time: axes can't honestly hold ₹ and $ together, and a
  // large series flattens the others into noise. Prefer the reporting currency
  // (mrrCurrency) when it has data so raw minor-unit magnitude (e.g. INR paise
  // vs USD cents) doesn't hijack the default chart view.
  const [revenueCur, setRevenueCur] = useState(null);
  useEffect(() => {
    if (revenueCurrencies.length > 0 && !revenueCurrencies.includes(revenueCur)) {
      const preferred = (mrrCurrency || "").toUpperCase();
      setRevenueCur(
        preferred && revenueCurrencies.includes(preferred)
          ? preferred
          : revenueCurrencies[0]
      );
    }
  }, [revenueCurrencies, revenueCur, mrrCurrency]);

  const recentInvoices = useMemo(
    () =>
      [...invoices]
        .sort((a, b) => new Date(b.created_at) - new Date(a.created_at))
        .slice(0, 6),
    [invoices]
  );

  // Period comparison — last 30 days vs the 30 before, computed from the
  // loaded sets (honest client-side deltas; MRR gets none because no history
  // endpoint exists to compare against).
  const DAY = 86_400_000;
  // eslint-disable-next-line react-hooks/purity -- wall-clock windowing is the point of these deltas
  const now = Date.now();
  const inWindow = (ts, start, end) => {
    const t = new Date(ts).getTime();
    return t >= start && t < end;
  };
  const newSubs30 = useMemo(
    () => subscriptions.filter((s) => inWindow(s.created_at, now - 30 * DAY, now)).length,
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [subscriptions]
  );
  const newSubsPrev30 = useMemo(
    () =>
      subscriptions.filter((s) => inWindow(s.created_at, now - 60 * DAY, now - 30 * DAY)).length,
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [subscriptions]
  );
  const subsDelta =
    newSubsPrev30 > 0
      ? Math.round(((newSubs30 - newSubsPrev30) / newSubsPrev30) * 100)
      : null;

  // MRR month-over-month, from the ledger's own movement math
  // (waterfall: starting → ending over the trailing month).
  const wf = data?.mrrWaterfall;
  const mrrDelta =
    wf && wf.starting_mrr > 0
      ? Math.round(((wf.ending_mrr - wf.starting_mrr) / wf.starting_mrr) * 100)
      : null;

  // Billed revenue in the selected chart currency: this 30d window vs prior.
  const revenueDelta = useMemo(() => {
    if (!revenueCur) return null;
    let cur30 = 0;
    let prev30 = 0;
    invoices.forEach((inv) => {
      if ((inv.currency || "USD").toUpperCase() !== revenueCur) return;
      if (inWindow(inv.created_at, now - 30 * DAY, now)) cur30 += inv.total || 0;
      else if (inWindow(inv.created_at, now - 60 * DAY, now - 30 * DAY)) prev30 += inv.total || 0;
    });
    if (prev30 <= 0) return null;
    return Math.round(((cur30 - prev30) / prev30) * 100);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [invoices, revenueCur]);

  // Activity feed: event type -> the object's addressable route.
  const OBJECT_ROUTES = {
    invoice: (id) => `/invoices/${id}`,
    subscription: (id) => `/subscriptions/${id}`,
    customer: (id) => `/customers/${id}`,
    plan: (id) => `/plans/${id}`,
    quote: (id) => `/quotes/${id}`,
    credit_note: (id) => `/credit-notes/${id}`,
  };
  const events = data?.events ?? [];
  const humanizeEvent = (type = "") =>
    type
      .replace(/[._]/g, " ")
      .replace(/^./, (c) => c.toUpperCase());

  // Subscription mix — current (non-canceled) subs by status. Count-based, so
  // it needs no FX and is honest across currencies.
  const subMix = useMemo(() => {
    const counts = {};
    subscriptions.forEach((s) => {
      if (s.status === "canceled") return;
      counts[s.status] = (counts[s.status] || 0) + 1;
    });
    return SUB_STATUS.filter((s) => counts[s.key]).map((s) => ({
      name: s.label,
      value: counts[s.key],
      color: s.color,
      hex: s.hex,
    }));
  }, [subscriptions]);
  const totalCurrentSubs = useMemo(
    () => subMix.reduce((sum, s) => sum + s.value, 0),
    [subMix]
  );

  // Receivables aging, in the reporting currency. Buckets are pre-normalized.
  const aging = data?.aging ?? null;
  const agingCur = aging?.reporting_currency || "USD";
  const agingTotal = aging?.total_outstanding ?? 0;
  const agingRows = useMemo(() => {
    const byLabel = {};
    (aging?.buckets || []).forEach((b) => {
      byLabel[b.label] = b;
    });
    return AGING_BANDS.map((band) => ({
      ...band,
      amount: byLabel[band.key]?.amount ?? 0,
      count: byLabel[band.key]?.count ?? 0,
    }));
  }, [aging]);

  // Total outage: header stays (so the page isn't blank) but the tiles are
  // replaced by a retryable error — never a page of zeros that looks like a
  // real, empty business.
  if (loadFailed) {
    return (
      <div>
        <PageHeader title="Home" description="A snapshot of your billing performance." />
        <ErrorState
          title="Couldn't load your dashboard"
          message="We couldn't reach your billing data. Check your connection and try again."
          onRetry={() => refetch()}
        />
      </div>
    );
  }

  return (
    <div>
      <OnboardingChecklist tenantId={auth?.user?.tenant_id} />
      <PageHeader
        title="Home"
        description="A snapshot of your billing performance."
        actions={
          <div className="flex flex-wrap gap-2">
            <Button variant="outline" size="sm" asChild>
              <Link to="/customers/new">
                <Plus className="h-4 w-4" />
                Customer
              </Link>
            </Button>
            <Button variant="outline" size="sm" asChild>
              <Link to="/subscriptions/new">
                <Plus className="h-4 w-4" />
                Subscription
              </Link>
            </Button>
            <Button size="sm" asChild>
              <Link to="/plans/new">
                <Plus className="h-4 w-4" />
                Plan
              </Link>
            </Button>
          </div>
        }
      />

      {/* Needs attention: the exception-first "what should I fix now" surface.
          Each source renders from its own settled query (progressive); a failed
          source shows "unavailable" and never a false "all clear". */}
      <section aria-label="Needs attention" className="mb-6 space-y-3">
        {/* Failed payments in recovery — the money exception, itemized. */}
        {showPaymentsCard && (
          <div className="overflow-hidden rounded-lg border border-destructive/20 bg-destructive/5">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-destructive/10 px-4 py-3">
              <div className="flex min-w-0 items-center gap-2.5">
                <CreditCard className="h-5 w-5 shrink-0 text-destructive" aria-hidden="true" />
                <div className="min-w-0">
                  <p className="text-sm font-semibold text-destructive">
                    {collectionsLoading
                      ? "Checking payments in recovery…"
                      : collectionsFailed
                        ? "Payments in recovery — data unavailable"
                        : `${failingCount.toLocaleString()} invoice${failingCount === 1 ? "" : "s"} failing collection`}
                  </p>
                  {!collectionsLoading && !collectionsFailed && atRiskAmount != null && (
                    <p className="text-xs text-destructive">
                      {formatCurrency(atRiskAmount, collectionsCurrency)} at risk
                      {fxExcluded.length ? ` (excludes ${fxExcluded.join(", ")})` : ""}
                    </p>
                  )}
                </div>
              </div>
              {!collectionsFailed && (
                <Button asChild variant="outline" size="sm">
                  <Link to="/collections">
                    View all
                    <ArrowRight className="h-3.5 w-3.5" />
                  </Link>
                </Button>
              )}
            </div>
            {collectionsLoading ? (
              <div className="space-y-2 p-4">
                {[0, 1, 2].map((i) => (
                  <Skeleton key={i} className="h-9 w-full" />
                ))}
              </div>
            ) : collectionsFailed ? (
              <p className="px-4 py-3 text-sm text-destructive/80" role="status">
                Couldn’t load the recovery queue — open{" "}
                <Link to="/collections" className="underline underline-offset-2">
                  Collections
                </Link>{" "}
                to retry.
              </p>
            ) : (
              <>
                <ul className="divide-y divide-destructive/10">
                  {failingInvoices.map((it) => (
                    <li key={it.id}>
                      <Link
                        to={`/invoices/${it.id}`}
                        className="flex flex-wrap items-center gap-x-3 gap-y-0.5 px-4 py-2.5 transition-colors hover:bg-destructive/10"
                      >
                        <span className="min-w-0 flex-1">
                          <span className="block truncate text-sm font-medium text-foreground">
                            {it.customer_name || "Unnamed customer"}{" "}
                            <span className="font-normal text-muted-foreground">· {it.invoice_number}</span>
                          </span>
                          <span className="block truncate text-xs text-muted-foreground">
                            {humanizeFailure(it.last_payment_error)} · {it.days_overdue}d overdue
                          </span>
                        </span>
                        <Money
                          amountMinor={it.amount_remaining}
                          currency={it.currency}
                          className="text-sm font-medium"
                        />
                      </Link>
                    </li>
                  ))}
                </ul>
                {failingCount > failingInvoices.length && (
                  <p className="border-t border-destructive/10 px-4 py-2 text-xs text-muted-foreground">
                    Showing {failingInvoices.length} of {failingCount.toLocaleString()} —{" "}
                    <Link to="/collections" className="text-primary underline-offset-2 hover:underline">
                      view all in Collections
                    </Link>
                  </p>
                )}
              </>
            )}
          </div>
        )}

        {/* Reconciliation, disputes, churn — count-appropriate exceptions. */}
        {(reconDiscrepancies > 0 || openDisputes > 0 || churnAlerts > 0) && (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            {reconDiscrepancies > 0 && (
              <Link
                to="/finance/reconciliation"
                className="flex items-center gap-3 rounded-lg border border-destructive/20 bg-destructive/5 px-4 py-3 transition-colors hover:bg-destructive/15"
              >
                <Scale className="h-5 w-5 shrink-0 text-destructive" aria-hidden="true" />
                <div className="min-w-0">
                  <p className="text-sm font-semibold text-destructive">
                    {reconDiscrepancies.toLocaleString()} reconciliation discrepanc
                    {reconDiscrepancies === 1 ? "y" : "ies"}
                  </p>
                  <p className="truncate text-xs text-destructive">The ledger doesn’t tie out</p>
                </div>
              </Link>
            )}
            {openDisputes > 0 && (
              <Link
                to="/disputes"
                className="flex items-center gap-3 rounded-lg border border-warning/20 bg-warning/5 px-4 py-3 transition-colors hover:bg-warning/15"
              >
                <FileQuestion className="h-5 w-5 shrink-0 text-warning" aria-hidden="true" />
                <div>
                  <p className="text-sm font-semibold text-warning">
                    {openDisputes} open dispute{openDisputes === 1 ? "" : "s"}
                  </p>
                  <p className="text-xs text-warning">Customers are waiting on you</p>
                </div>
              </Link>
            )}
            {churnAlerts > 0 && (
              <Link
                to="/churn"
                className="flex items-center gap-3 rounded-lg border border-warning/20 bg-warning/5 px-4 py-3 transition-colors hover:bg-warning/15"
              >
                <TrendingDown className="h-5 w-5 shrink-0 text-warning" aria-hidden="true" />
                <div>
                  <p className="text-sm font-semibold text-warning">
                    {churnAlerts} churn alert{churnAlerts === 1 ? "" : "s"}
                  </p>
                  <p className="text-xs text-warning">Risk scores spiked — review them</p>
                </div>
              </Link>
            )}
          </div>
        )}

        {/* Resolved state — only when every source settled with nothing to do. */}
        {allClear && (
          <div className="flex items-center gap-2 rounded-lg border border-border bg-muted/30 px-4 py-2.5 text-sm text-muted-foreground">
            <CheckCircle2 className="h-4 w-4 text-success" aria-hidden="true" />
            You’re all caught up — the books reconcile, no payments are in recovery, and there are
            no open disputes or churn alerts.
          </div>
        )}
      </section>

      {/* KPI row */}
      {loading ? (
        <CardGridSkeleton count={4} />
      ) : (
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
          <StatCard
            label="MRR"
            value={mrr != null ? mrr : "—"}
            format={(n) => formatCurrencyHeadline(n, mrrCurrency)}
            icon={DollarSign}
            delta={mrrDelta != null ? `${mrrDelta > 0 ? "+" : ""}${mrrDelta}%` : undefined}
            deltaType={mrrDelta > 0 ? "positive" : mrrDelta < 0 ? "negative" : "neutral"}
            hint={mrrDelta != null ? "vs 30 days ago" : "Monthly recurring revenue"}
            to="/overview"
            definition="Monthly recurring revenue across active subscriptions, normalized to your reporting currency. The delta compares against the trailing month's starting MRR (from the MRR movement waterfall)."
          />
          <StatCard
            label="Active Subscriptions"
            value={activeSubs}
            icon={Users}
            delta={subsDelta != null ? `${subsDelta > 0 ? "+" : ""}${subsDelta}%` : undefined}
            deltaType={subsDelta > 0 ? "positive" : subsDelta < 0 ? "negative" : "neutral"}
            hint={`${newSubs30} new in last 30 days`}
            to="/subscriptions"
            definition="Currently active subscriptions. The delta compares new subscriptions in the last 30 days against the 30 days before."
          />
          <StatCard
            label="Churn"
            value={churnRate != null ? `${churnRate.toFixed(1)}%` : "—"}
            icon={TrendingDown}
            hint="Canceled vs. total"
            to="/churn"
            definition="Canceled subscriptions as a share of active + canceled. Count-based, not revenue-weighted."
          />
          <StatCard
            label="Recovered Revenue"
            value={recovered != null ? recovered : "—"}
            format={(n) => formatCurrencyHeadline(n, recoveredCurrency)}
            icon={RotateCcw}
            hint="Via smart dunning"
            to="/dunning"
            definition="Revenue collected by automatic dunning retries after an initial payment failure."
          />
        </div>
      )}

      {/* Charts row: revenue trend (wide) + live subscription mix */}
      <div className="mt-6 grid grid-cols-1 gap-4 xl:grid-cols-12">
        <Card className="xl:col-span-8">
          <CardHeader className="flex flex-row items-center justify-between space-y-0">
            <div className="flex items-center gap-3">
              <CardTitle className="text-base">Revenue over time</CardTitle>
              {revenueDelta != null && (
                <span
                  className={cn(
                    "inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-xs font-medium tabular-nums",
                    revenueDelta >= 0 ? "bg-success/5 text-success" : "bg-destructive/5 text-destructive"
                  )}
                  title="Billed in the selected currency, last 30 days vs the 30 before"
                >
                  {revenueDelta >= 0 ? "↑" : "↓"} {Math.abs(revenueDelta)}% vs prior 30d
                </span>
              )}
            </div>
            {revenueCurrencies.length > 1 && (
              <div className="flex items-center gap-1 rounded-lg bg-muted p-0.5" role="group" aria-label="Chart currency">
                {revenueCurrencies.map((c) => (
                  <button
                    key={c}
                    type="button"
                    onClick={() => setRevenueCur(c)}
                    aria-pressed={revenueCur === c}
                    className={cn(
                      "rounded-md px-2.5 py-1 text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
                      revenueCur === c
                        ? "bg-white text-foreground shadow-sm"
                        : "text-muted-foreground hover:text-foreground"
                    )}
                  >
                    {c}
                  </button>
                ))}
              </div>
            )}
          </CardHeader>
          <CardContent>
            {loading ? (
              <Skeleton className="h-80 w-full" />
            ) : revenueSeries.length > 0 && revenueCur ? (
              <div role="img" aria-label={`Revenue over time in ${revenueCur}, daily totals for the last 90 days`}>
              <AreaChart
                {...chartDefaults}
                className="h-80"
                data={revenueSeries}
                index="date"
                categories={[revenueCur]}
                colors={["emerald"]}
                valueFormatter={revenueFormatter}
                customTooltip={revenueTooltip}
                showLegend={false}
                showGradient
                startEndOnly
                curveType="monotone"
                yAxisWidth={64}
              />
              </div>
            ) : (
              <EmptyState
                icon={BarChart3}
                title="No revenue yet"
                description="Revenue will appear here once you start issuing invoices."
              />
            )}
          </CardContent>
        </Card>

        {/* Subscription mix — a live donut of who's paying you right now */}
        <Card className="xl:col-span-4">
          <CardHeader className="flex flex-row items-center justify-between space-y-0">
            <CardTitle className="text-base">Subscription mix</CardTitle>
            <Link
              to="/subscriptions"
              className="text-sm font-medium text-success hover:underline"
            >
              View all
            </Link>
          </CardHeader>
          <CardContent>
            {loading ? (
              <Skeleton className="h-80 w-full" />
            ) : subMix.length === 0 ? (
              <EmptyState
                icon={Users}
                title="No active subscriptions"
                description="Active, trialing, and past-due subscriptions appear here."
              />
            ) : (
              <div>
                <div role="img" aria-label={`Subscription mix: ${totalCurrentSubs} current subscriptions by status`}>
                <DonutChart
                  {...chartDefaults}
                  className="mx-auto h-44"
                  data={subMix}
                  category="value"
                  index="name"
                  colors={subMix.map((s) => s.color)}
                  valueFormatter={(v) => v.toLocaleString()}
                  customTooltip={subMixTooltip}
                  showLabel
                  label={`${totalCurrentSubs.toLocaleString()}`}
                />
              </div>
                <dl className="mt-6 space-y-2.5">
                  {subMix.map((s) => (
                    <div key={s.name} className="flex items-center justify-between text-sm">
                      <dt className="flex items-center gap-2 text-muted-foreground">
                        <span
                          className="h-2.5 w-2.5 rounded-full"
                          style={{ backgroundColor: s.hex }}
                        />
                        {s.name}
                      </dt>
                      <dd className="font-medium tabular-nums text-foreground">
                        {s.value.toLocaleString()}
                        <span className="ml-1.5 text-xs text-muted-foreground">
                          {Math.round((s.value / totalCurrentSubs) * 100)}%
                        </span>
                      </dd>
                    </div>
                  ))}
                </dl>
              </div>
            )}
          </CardContent>
        </Card>
      </div>

      {/* Operational row: latest activity + where the money is stuck */}
      <div className="mt-4 grid grid-cols-1 gap-4 xl:grid-cols-12">
        <Card className="xl:col-span-5">
          <CardHeader className="flex flex-row items-center justify-between space-y-0">
            <CardTitle className="text-base">Recent invoices</CardTitle>
            <Link to="/invoices" className="text-sm font-medium text-success hover:underline">
              View all
            </Link>
          </CardHeader>
          <CardContent className="px-0 pb-0">
            {loading ? (
              <div className="space-y-3 px-6 pb-6">
                {Array.from({ length: 5 }).map((_, i) => (
                  <Skeleton key={i} className="h-8 w-full" />
                ))}
              </div>
            ) : recentInvoices.length === 0 ? (
              <EmptyState title="No invoices yet" />
            ) : (
              <Table>
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="pl-6">Customer</TableHead>
                    <TableHead className="pr-6 text-right sm:pr-4">Amount</TableHead>
                    <TableHead className="hidden pr-6 text-right sm:table-cell">Status</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {recentInvoices.map((inv) => (
                    <TableRow
                      key={inv.id}
                      onClick={() => navigate(`/invoices/${inv.id}`)}
                      className="cursor-pointer"
                    >
                      {/* The row's ONE activation point is a real link (same
                          semantics as DataTable v2 — no role=button on tr). */}
                      <TableCell className="pl-6">
                        <Link
                          to={`/invoices/${inv.id}`}
                          onClick={(e) => e.stopPropagation()}
                          className="block rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                        >
                          <div className="truncate text-sm font-medium text-foreground">
                            {customerNames[inv.customer_id] || "Customer"}
                          </div>
                          <div className="text-xs text-muted-foreground">
                            {formatDate(inv.created_at)}
                          </div>
                        </Link>
                      </TableCell>
                      <TableCell className="pr-6 text-right tabular-nums sm:pr-4">
                        <Money amountMinor={inv.total} currency={inv.currency} />
                        <div className="mt-1 flex justify-end sm:hidden">
                          <StatusBadge status={inv.status || "unknown"} />
                        </div>
                      </TableCell>
                      <TableCell className="hidden pr-6 text-right sm:table-cell">
                        <StatusBadge status={inv.status || "unknown"} />
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </CardContent>
        </Card>

        {/* Activity — the latest business events, each linking to its object */}
        <Card className="xl:col-span-4">
          <CardHeader className="flex flex-row items-center justify-between space-y-0">
            <CardTitle className="text-base">Activity</CardTitle>
            <Link to="/events" className="text-sm font-medium text-success hover:underline">
              View all
            </Link>
          </CardHeader>
          <CardContent>
            {loading ? (
              <div className="space-y-3">
                {Array.from({ length: 5 }).map((_, i) => (
                  <Skeleton key={i} className="h-8 w-full" />
                ))}
              </div>
            ) : events.length === 0 ? (
              <EmptyState
                icon={Activity}
                title="No activity yet"
                description="Business events appear here as they happen."
              />
            ) : (
              <ol className="space-y-3">
                <MotionStagger step={45}>
                {events.map((ev) => {
                  const route = OBJECT_ROUTES[ev.object_type]?.(ev.object_id);
                  const row = (
                    <>
                      <p className="truncate text-sm font-medium text-foreground">
                        {humanizeEvent(ev.type)}
                      </p>
                      <p className="text-xs text-muted-foreground">
                        {formatDateTime(ev.created_at)}
                      </p>
                    </>
                  );
                  return (
                    <li key={ev.id}>
                      {route ? (
                        <Link
                          to={route}
                          className="block rounded-md px-2 py-1 -mx-2 transition-colors hover:bg-muted/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                        >
                          {row}
                        </Link>
                      ) : (
                        <div className="px-2 py-1 -mx-2">{row}</div>
                      )}
                    </li>
                  );
                })}
                </MotionStagger>
              </ol>
            )}
          </CardContent>
        </Card>

        {/* Receivables aging — how much is owed and how stale it's getting */}
        <Card className="xl:col-span-3">
          <CardHeader className="flex flex-row items-center justify-between space-y-0">
            <CardTitle className="text-base">Receivables</CardTitle>
            <Link
              to="/finance/invoice-aging"
              className="text-sm font-medium text-success hover:underline"
            >
              Aging
            </Link>
          </CardHeader>
          <CardContent>
            {loading ? (
              <Skeleton className="h-56 w-full" />
            ) : agingTotal === 0 ? (
              <EmptyState
                icon={CheckCircle2}
                title="Nothing outstanding"
                description="Open invoice balances appear here as they age."
              />
            ) : (
              <div>
                <p className="text-3xl font-semibold tracking-tight tabular-nums text-foreground">
                  {formatCurrencyHeadline(agingTotal, agingCur)}
                </p>
                <p className="mt-1 text-xs text-muted-foreground">
                  Outstanding across {aging?.total_count ?? 0} open invoice
                  {(aging?.total_count ?? 0) === 1 ? "" : "s"}
                </p>
                <div className="mt-5 space-y-3">
                  {agingRows.map((band) => {
                    const pct = agingTotal ? (band.amount / agingTotal) * 100 : 0;
                    return (
                      <Link
                        key={band.key}
                        to="/finance/invoice-aging"
                        className="block rounded-md px-2 py-1 -mx-2 transition-colors hover:bg-muted/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                      >
                        <div className="flex items-baseline justify-between text-sm">
                          <span className="text-muted-foreground">{band.label}</span>
                          <span className="font-medium tabular-nums text-foreground">
                            {formatCurrencyHeadline(band.amount, agingCur)}
                          </span>
                        </div>
                        <div className="mt-1.5 h-1.5 overflow-hidden rounded-full bg-muted">
                          <div
                            className="h-full rounded-full"
                            style={{ width: `${pct}%`, backgroundColor: band.hex }}
                          />
                        </div>
                      </Link>
                    );
                  })}
                </div>
              </div>
            )}
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
