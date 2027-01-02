import { useMemo } from "react";
import { useNavigate } from "react-router";
import { Plus, Repeat } from "lucide-react";

import { useQuery } from "@tanstack/react-query";

import { endpoints } from "../lib/api";
import { useCustomers, usePlans } from "@/lib/useCustomers";
import { useDebounce } from "../hooks/useDebounce";
import { useUrlState, useResetPageOnChange } from "@/lib/useUrlState";
import { formatDate } from "@/lib/utils";
import { Money } from "@/components/ui/money";
import { PageHeader } from "@/components/patterns/PageHeader";
import { DataTable } from "@/components/patterns/DataTable";
import { Button } from "@/components/ui/button";
import { StatusBadge } from "@/components/ui/status-badge";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";

const PAGE_SIZE = 10;

export default function Subscriptions() {
  const navigate = useNavigate();

  // List state in the URL so returning from a subscription restores the exact
  // page / search / filters (useUrlState).
  const [search, setSearch] = useUrlState("q", "");
  const [page, setPage] = useUrlState("page", 1, { parse: Number });
  const [statusFilter, setStatusFilter] = useUrlState("status", "all");
  const [planFilter, setPlanFilter] = useUrlState("plan", "all");
  const [dateFilter, setDateFilter] = useUrlState("date", "all");
  const debouncedSearch = useDebounce(search, 500);

  // Every filter is server-driven (q/page/status/plan/date) — filtering only
  // the fetched page client-side silently hid matches on other pages. Each
  // param combination is its own cache entry; customers and plans come from
  // the shared reference-data hooks.
  const startedAfter = useMemo(() => {
    if (dateFilter === "30_days") {
      const d = new Date();
      d.setDate(d.getDate() - 30);
      return d.toISOString();
    }
    if (dateFilter === "this_month") {
      const now = new Date();
      return new Date(now.getFullYear(), now.getMonth(), 1).toISOString();
    }
    return "";
  }, [dateFilter]);
  const {
    data: subsData,
    isLoading: loading,
    isFetching,
    error: queryError,
    refetch,
  } = useQuery({
    queryKey: [
      "subscriptions",
      { q: debouncedSearch, page, status: statusFilter, plan: planFilter, startedAfter },
    ],
    queryFn: async () => {
      const res = await endpoints.getSubscriptions({
        q: debouncedSearch,
        page,
        limit: PAGE_SIZE,
        status: statusFilter === "all" ? "" : statusFilter,
        plan_id: planFilter === "all" ? "" : planFilter,
        started_after: startedAfter,
      });
      return res?.data?.data || [];
    },
    placeholderData: (prev) => prev,
  });
  const subs = useMemo(() => subsData || [], [subsData]);
  const error = queryError
    ? queryError?.response?.data?.error?.message ||
      queryError?.message ||
      "Failed to load subscriptions"
    : null;

  const { customers: customerList, isLoading: customersLoading } = useCustomers();
  const { plans: planList, isLoading: plansLoading } = usePlans();
  const customers = useMemo(() => {
    const map = {};
    customerList.forEach((c) => {
      map[c.id] = c;
    });
    return map;
  }, [customerList]);
  const plans = useMemo(() => {
    const map = {};
    planList.forEach((p) => {
      map[p.id] = p;
    });
    return map;
  }, [planList]);

  // Reset to page 1 when any filter changes (URL-safe: separate tick, skips
  // mount so a page restored from the URL survives).
  useResetPageOnChange(setPage, [debouncedSearch, statusFilter, planFilter, dateFilter]);


  const hasFilters =
    search || statusFilter !== "all" || planFilter !== "all" || dateFilter !== "all";

  const columns = [
    {
      key: "customer",
      header: "Customer",
      cell: (s) => {
        const customer = customers[s.customer_id];
        if (!customer && customersLoading) {
          return <span className="text-muted-foreground">…</span>;
        }
        return (
          <div>
            <div className="text-sm font-medium text-foreground">
              {customer?.name || "Unknown"}
            </div>
            <div className="text-sm text-muted-foreground">
              {customer?.email || "No email"}
            </div>
          </div>
        );
      },
    },
    {
      key: "status",
      header: "Status",
      cell: (s) => (
        <StatusBadge status={s.status || "unknown"} />
      ),
    },
    {
      key: "plan",
      header: "Plan",
      cell: (s) => (
        <span className="text-muted-foreground">
          {plans[s.plan_id]?.name || (plansLoading ? "…" : s.plan_id?.slice(0, 8))}
        </span>
      ),
    },
    {
      key: "amount",
      header: "List price",
      align: "right",
      cell: (s) => {
        const plan = plans[s.plan_id];
        if (!plan && plansLoading) {
          return <span className="text-muted-foreground">…</span>;
        }
        const price = plan?.prices?.[0];
        const amount = price ? price.amount : 0;
        const currency = price ? price.currency : "USD";
        const interval = plan?.interval_unit === "year" ? "yr" : "mo";
        return (
          <span className="tabular-nums text-foreground">
            <Money amountMinor={amount} currency={currency} />{" "}
            <span className="text-muted-foreground">/ {interval}</span>
          </span>
        );
      },
    },
    {
      key: "start",
      header: "Start date",
      cell: (s) => (
        <span className="text-muted-foreground">
          {formatDate(s.current_period_start)}
        </span>
      ),
    },
    {
      key: "next",
      header: "Next invoice",
      cell: (s) => (
        <span className="text-muted-foreground">
          {formatDate(s.current_period_end)}
        </span>
      ),
    },
  ];

  return (
    <div>
      <PageHeader
        title="Subscriptions"
        description="Every recurring contract with its plan, list price and next invoice date. Filter by status or plan to work trials, past-due accounts and cancellations."
        actions={
          <Button onClick={() => navigate("/subscriptions/new")}>
            <Plus className="h-4 w-4" />
            Add subscription
          </Button>
        }
      />

      <DataTable
        columns={columns}
        data={subs}
        loading={loading}
        isFetching={isFetching}
        error={error}
        onRetry={refetch}
        rowHref={(row) => `/subscriptions/${row.id}`}
        search={{
          value: search,
          onChange: setSearch,
          placeholder: "Search by customer name, email, or ID...",
        }}
        toolbar={
          <>
            <Select value={statusFilter} onValueChange={setStatusFilter}>
              <SelectTrigger className="w-[150px]">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">Status: All</SelectItem>
                <SelectItem value="active">Active</SelectItem>
                <SelectItem value="paused">Paused</SelectItem>
                <SelectItem value="trialing">Trialing</SelectItem>
                <SelectItem value="past_due">Past Due</SelectItem>
                <SelectItem value="canceled">Canceled</SelectItem>
              </SelectContent>
            </Select>

            <Select value={planFilter} onValueChange={setPlanFilter}>
              <SelectTrigger className="w-[160px]">
                <SelectValue placeholder="Plan: All" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">Plan: All</SelectItem>
                {Object.values(plans).map((plan) => (
                  <SelectItem key={plan.id} value={plan.id}>
                    {plan.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>

            <Select value={dateFilter} onValueChange={setDateFilter}>
              <SelectTrigger className="w-[150px]">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">Date: All time</SelectItem>
                <SelectItem value="30_days">Last 30 days</SelectItem>
                <SelectItem value="this_month">This month</SelectItem>
              </SelectContent>
            </Select>
          </>
        }
        empty={{
          icon: Repeat,
          title: hasFilters ? "No matching subscriptions" : "No subscriptions yet",
          description: hasFilters
            ? "Try adjusting your search or filters."
            : "Create a subscription to start recurring billing.",
          action: !hasFilters ? (
            <Button onClick={() => navigate("/subscriptions/new")}>
              <Plus className="h-4 w-4" />
              Add subscription
            </Button>
          ) : null,
        }}
        pagination={{
          page,
          onPrev: () => setPage((p) => Math.max(1, p - 1)),
          onNext: () => setPage((p) => p + 1),
          hasNext: subs.length >= PAGE_SIZE,
        }}
      />

    </div>
  );
}
