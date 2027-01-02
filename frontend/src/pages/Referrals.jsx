import { useMemo, useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { useCustomers } from "@/lib/useCustomers";
import { Plus, Users, DollarSign, Clock, Share2, KeyRound, Copy } from "lucide-react";

import { endpoints } from "../lib/api";
import { errorMessage } from "@/lib/httpError";
import { toast } from "@/components/ui/sonner";
import { formatCurrency, formatDate, toMinorUnits } from "@/lib/utils";
import { useUrlState, useResetPageOnChange } from "@/lib/useUrlState";
import { useTableSort, sortRows } from "@/lib/tableSort";
import { LIST_PAGE_SIZE, fetchAllPages, pageSlice } from "@/lib/pagination";
import { Money } from "@/components/ui/money";
import { PageHeader } from "@/components/patterns/PageHeader";
import { StatCard } from "@/components/patterns/StatCard";
import { DataTable } from "@/components/patterns/DataTable";
import { ListNotice } from "@/components/patterns/ListNotice";
import { FormField } from "@/components/patterns/FormField";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { StatusBadge } from "@/components/ui/status-badge";
import {
  Sheet,
  SheetContent,
  SheetHeader,
  SheetTitle,
  SheetDescription,
  SheetFooter,
} from "@/components/ui/sheet";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";

function Referrals() {
  const [showCreate, setShowCreate] = useState(false);
  const [showGenerate, setShowGenerate] = useState(false);
  const [codeCustomerId, setCodeCustomerId] = useState("");
  const [generatedCode, setGeneratedCode] = useState(null);
  const [form, setForm] = useState({
    referrer_id: "",
    referred_id: "",
    reward_amount: "5.00",
    currency: "USD",
  });

  const queryClient = useQueryClient();
  // Reference data from the shared cache (ADR-005) — one fetch across the app.
  const { customers } = useCustomers();

  const [page, setPage] = useUrlState("page", 1, { parse: Number });
  // URL-persisted sort over the complete (page-through) set — Batch F3.
  const { sort, sortKey, onSortChange } = useTableSort();

  // The StatCards below (total / rewards paid / pending) sum every referral, so
  // the page holds the complete set — page through it to a bounded cap rather
  // than let the backend default (per_page 50) silently drop rows. (BACKEND GAP:
  // add a total / stats to /referrals for true server-side pagination.)
  const {
    data,
    isLoading: loading,
    error: queryError,
    refetch,
  } = useQuery({
    queryKey: ["referrals", "all"],
    queryFn: () =>
      fetchAllPages((offset, limit) =>
        endpoints
          .getReferrals({ page: offset / limit + 1, per_page: limit })
          .then((r) => (Array.isArray(r.data?.data) ? r.data.data : [])),
      ),
    placeholderData: (prev) => prev,
  });
  const referrals = useMemo(() => data?.rows ?? [], [data]);
  const truncated = data?.truncated ?? false;
  const error = queryError
    ? errorMessage(queryError, "Failed to load referrals")
    : null;
  // A sort change starts back at page 1 (URL-safe: separate tick, skips mount).
  useResetPageOnChange(setPage, [sortKey]);

  const generateMutation = useMutation({
    mutationFn: (customerId) => endpoints.generateReferralCode({ customer_id: customerId }),
    onSuccess: (res) => {
      const code = res?.data?.data?.code;
      setGeneratedCode(code || null);
      if (code) toast.success("Referral code issued.");
    },
    onError: (err) => {
      toast.error(errorMessage(err, "Failed to generate referral code"));
    },
  });

  const handleGenerate = (e) => {
    e.preventDefault();
    if (!codeCustomerId) return;
    generateMutation.mutate(codeCustomerId);
  };

  const handleCopyCode = async () => {
    if (!generatedCode) return;
    try {
      await navigator.clipboard.writeText(generatedCode);
      toast.success("Copied referral code.");
    } catch {
      toast.error("Could not copy code.");
    }
  };

  const createMutation = useMutation({
    mutationFn: (payload) => endpoints.createReferral(payload),
    onSuccess: () => {
      setShowCreate(false);
      setForm({ referrer_id: "", referred_id: "", reward_amount: "5.00", currency: "USD" });
      queryClient.invalidateQueries({ queryKey: ["referrals"] });
    },
    onError: (err) => {
      toast.error(errorMessage(err, "Failed to create referral"));
    },
  });
  const creating = createMutation.isPending;

  const qualifyMutation = useMutation({
    mutationFn: (id) => endpoints.qualifyReferral(id),
    onSuccess: () => {
      toast.success("Referral qualified — reward is claimable.");
      queryClient.invalidateQueries({ queryKey: ["referrals"] });
    },
    onError: (err) => {
      toast.error(errorMessage(err, "Failed to qualify referral"));
    },
  });
  // mutation.variables holds the id in flight, so the per-row disable is preserved.
  const qualifying = qualifyMutation.isPending ? qualifyMutation.variables : null;

  const handleCreate = (e) => {
    e.preventDefault();
    if (!form.referrer_id || !form.referred_id) {
      toast.error("Select both a referrer and a referred customer.");
      return;
    }
    createMutation.mutate({
      referrer_id: form.referrer_id,
      referred_id: form.referred_id,
      reward_amount: toMinorUnits(form.reward_amount, form.currency),
      currency: form.currency,
    });
  };

  const rewardedByCurrency = referrals
    .filter((r) => r.status === "rewarded")
    .reduce((acc, curr) => {
      const cur = curr.currency || "USD";
      acc[cur] = (acc[cur] || 0) + (curr.reward_amount || 0);
      return acc;
    }, {});
  const rewardCurrencies = Object.keys(rewardedByCurrency);
  const totalRewardsDisplay =
    rewardCurrencies.length === 0
      ? formatCurrency(0, "USD")
      : rewardCurrencies.length === 1
        ? formatCurrency(rewardedByCurrency[rewardCurrencies[0]], rewardCurrencies[0])
        : rewardCurrencies.map((c) => formatCurrency(rewardedByCurrency[c], c)).join(" · ");
  const pendingCount = referrals.filter((r) => r.status === "pending").length;

  const columns = [
    {
      key: "code",
      header: "Code",
      cell: (r) => (
        <span className="rounded-md bg-muted px-2 py-1 font-mono text-sm text-foreground">
          {r.code}
        </span>
      ),
    },
    {
      key: "status",
      header: "Status",
      sortable: true,
      sortValue: (r) => r.status,
      cell: (r) => (
        <StatusBadge status={r.status} />
      ),
    },
    {
      key: "reward",
      header: "Reward",
      align: "right",
      sortable: true,
      // Minor units; cross-currency ordering compares raw minor amounts (same
      // caveat as the Invoices amount sort). Single-currency tenants sort exactly.
      sortValue: (r) => r.reward_amount,
      cell: (r) => <Money amountMinor={r.reward_amount} currency={r.currency || "USD"} />,
    },
    {
      key: "created",
      header: "Created",
      sortable: true,
      sortValue: (r) => r.created_at || "",
      cell: (r) => <span className="text-muted-foreground">{formatDate(r.created_at)}</span>,
    },
    {
      key: "actions",
      header: "",
      align: "right",
      cell: (r) =>
        r.status === "pending" && (
          <Button
            size="sm"
            variant="outline"
            disabled={qualifying === r.id}
            onClick={(e) => {
              e.stopPropagation();
              qualifyMutation.mutate(r.id);
            }}
          >
            {qualifying === r.id ? "Qualifying…" : "Qualify"}
          </Button>
        ),
    },
  ];

  // Sort the full set, THEN paginate (ordering spans everything).
  const pagedReferrals = pageSlice(sortRows(referrals, sort, columns), page);

  return (
    <div>
      <PageHeader
        title="Referral Program"
        description="Manage your customer referral program and track rewards."
        actions={
          <div className="flex items-center gap-2">
            <Button
              variant="outline"
              onClick={() => {
                setGeneratedCode(null);
                setCodeCustomerId("");
                setShowGenerate(true);
              }}
            >
              <KeyRound className="h-4 w-4" />
              Generate code
            </Button>
            <Button onClick={() => setShowCreate(true)}>
              <Plus className="h-4 w-4" />
              Create referral
            </Button>
          </div>
        }
      />

      <div className="mb-6 grid grid-cols-1 gap-4 sm:grid-cols-3">
        <StatCard label="Total Referrals" value={referrals.length.toLocaleString()} icon={Users} />
        <StatCard label="Total Rewards Paid" value={totalRewardsDisplay} icon={DollarSign} />
        <StatCard label="Pending" value={pendingCount.toLocaleString()} icon={Clock} />
      </div>

      {truncated && (
        <ListNotice>
          Showing the first {referrals.length.toLocaleString()} referrals. Use the
          API for the complete set.
        </ListNotice>
      )}

      <DataTable
        columns={columns}
        data={pagedReferrals}
        sort={sort}
        onSortChange={onSortChange}
        loading={loading}
        error={error}
        onRetry={refetch}
        empty={{
          icon: Share2,
          title: "No referrals yet",
          description: "Create your first referral to start tracking rewards.",
          action: (
            <Button onClick={() => setShowCreate(true)}>
              <Plus className="h-4 w-4" />
              Create referral
            </Button>
          ),
        }}
        pagination={{
          page,
          pageSize: LIST_PAGE_SIZE,
          total: referrals.length,
          onPageChange: setPage,
        }}
      />

      <Sheet open={showGenerate} onOpenChange={setShowGenerate}>
        <SheetContent side="right" className="w-full sm:max-w-md">
          <SheetHeader>
            <SheetTitle>Generate referral code</SheetTitle>
            <SheetDescription>
              Issue a shareable referral code for an existing customer. It will appear in their portal.
            </SheetDescription>
          </SheetHeader>

          <form
            id="generate-referral-code-form"
            onSubmit={handleGenerate}
            className="flex-1 space-y-6 overflow-y-auto px-6 py-6"
          >
            <FormField label="Customer" htmlFor="code_customer_id" required>
              <Select
                value={codeCustomerId}
                onValueChange={(v) => {
                  setCodeCustomerId(v);
                  setGeneratedCode(null);
                }}
              >
                <SelectTrigger id="code_customer_id">
                  <SelectValue placeholder="Select customer..." />
                </SelectTrigger>
                <SelectContent>
                  {customers.map((c) => (
                    <SelectItem key={c.id} value={c.id}>
                      {c.name} ({c.email})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </FormField>

            {generatedCode && (
              <div className="rounded-md border border-border bg-muted/40 p-4">
                <p className="mb-1.5 text-xs font-medium text-muted-foreground">Issued code</p>
                <div className="flex items-center justify-between gap-2">
                  <code className="font-mono text-sm font-semibold text-foreground">
                    {generatedCode}
                  </code>
                  <Button type="button" size="sm" variant="outline" onClick={handleCopyCode}>
                    <Copy className="h-3.5 w-3.5" />
                    Copy
                  </Button>
                </div>
              </div>
            )}
          </form>

          <SheetFooter>
            <Button type="button" variant="outline" onClick={() => setShowGenerate(false)}>
              Close
            </Button>
            <Button
              type="submit"
              form="generate-referral-code-form"
              disabled={generateMutation.isPending || !codeCustomerId}
            >
              {generateMutation.isPending ? "Generating..." : "Generate code"}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      <Sheet open={showCreate} onOpenChange={setShowCreate}>
        <SheetContent side="right" className="w-full sm:max-w-lg">
          <SheetHeader>
            <SheetTitle>Create referral</SheetTitle>
            <SheetDescription>Link a referrer to a new customer and set the reward.</SheetDescription>
          </SheetHeader>

          <form
            id="create-referral-form"
            onSubmit={handleCreate}
            className="flex-1 space-y-6 overflow-y-auto px-6 py-6"
          >
            <FormField label="Referrer (who referred)" htmlFor="referrer_id" required>
              <Select
                value={form.referrer_id}
                onValueChange={(v) => setForm({ ...form, referrer_id: v })}
              >
                <SelectTrigger id="referrer_id">
                  <SelectValue placeholder="Select referrer..." />
                </SelectTrigger>
                <SelectContent>
                  {customers.map((c) => (
                    <SelectItem key={c.id} value={c.id}>
                      {c.name} ({c.email})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </FormField>

            <FormField label="Referred (new customer)" htmlFor="referred_id" required>
              <Select
                value={form.referred_id}
                onValueChange={(v) => setForm({ ...form, referred_id: v })}
              >
                <SelectTrigger id="referred_id">
                  <SelectValue placeholder="Select referred customer..." />
                </SelectTrigger>
                <SelectContent>
                  {customers
                    .filter((c) => c.id !== form.referrer_id)
                    .map((c) => (
                      <SelectItem key={c.id} value={c.id}>
                        {c.name} ({c.email})
                      </SelectItem>
                    ))}
                </SelectContent>
              </Select>
            </FormField>

            <FormField
              label="Currency"
              htmlFor="referral_currency"
              required
            >
              <Select
                value={form.currency}
                onValueChange={(value) => setForm({ ...form, currency: value })}
              >
                <SelectTrigger id="referral_currency">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {["USD", "INR", "EUR", "GBP"].map((c) => (
                    <SelectItem key={c} value={c}>
                      {c}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </FormField>

            <FormField
              label={`Reward amount (${form.currency})`}
              htmlFor="reward_amount"
              required
              description="Amount paid to the referrer once the referral qualifies."
            >
              <Input
                id="reward_amount"
                type="number"
                min="0"
                step="any"
                required
                value={form.reward_amount}
                onChange={(e) => setForm({ ...form, reward_amount: e.target.value })}
              />
            </FormField>
          </form>

          <SheetFooter>
            <Button type="button" variant="outline" onClick={() => setShowCreate(false)}>
              Cancel
            </Button>
            <Button type="submit" form="create-referral-form" disabled={creating}>
              {creating ? "Creating..." : "Create referral"}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>
    </div>
  );
}

export default Referrals;
