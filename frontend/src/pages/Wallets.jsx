import { errorMessage } from "@/lib/httpError";
import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { Plus, Wallet2 } from "lucide-react";

import { endpoints as api } from "../lib/api";
import { CustomerName, CustomerSelect } from "@/components/patterns/CustomerSelect";
import { useCustomers } from "@/lib/useCustomers";
import { useUrlState, useResetPageOnChange } from "@/lib/useUrlState";
import { useTableSort, sortRows } from "@/lib/tableSort";
import { LIST_PAGE_SIZE, pageSlice } from "@/lib/pagination";
import { PageHeader } from "@/components/patterns/PageHeader";
import { DataTable } from "@/components/patterns/DataTable";
import { ListNotice } from "@/components/patterns/ListNotice";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from "@/components/ui/dialog";
import { Label } from "@/components/ui/label";
import { ConfirmDialog } from "@/components/ui/confirm-dialog";
import { FormSheet } from "@/components/patterns/FormSheet";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { toast } from "@/components/ui/sonner";
import { toMinorUnits, fromMinorUnits, formatCurrency, currencyStep } from "@/lib/utils";

const fmtMoney = (minor, currency) => formatCurrency(minor || 0, currency);

// Prepaid wallets (Lago-parity B1): balances, top-ups, and movement history.
// A row opens the wallet's object page (/wallets/:id) for the full ledger.
// /wallets caps at 500 rows and takes NO offset, so this view can load at most
// the first 500. (BACKEND GAP: add offset + total to /wallets so wallets past
// 500 are reachable and paginable server-side.)
const WALLET_LIMIT = 500;

const Wallets = () => {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [search, setSearch] = useUrlState("q", "");
  const [page, setPage] = useUrlState("page", 1, { parse: Number });
  // URL-persisted sort over the loaded (≤WALLET_LIMIT) set — Batch F3.
  const { sort, sortKey, onSortChange } = useTableSort();

  const [createOpen, setCreateOpen] = useState(false);
  const [createForm, setCreateForm] = useState({ customer_id: "", currency: "INR" });
  const [topUpWallet, setTopUpWallet] = useState(null);
  const [topUpForm, setTopUpForm] = useState({ amount: "", source: "manual" });
  const [autoWallet, setAutoWallet] = useState(null);
  const [autoForm, setAutoForm] = useState({ threshold: "", amount: "" });
  const [closingWallet, setClosingWallet] = useState(null);
  const [closeResult, setCloseResult] = useState(null);
  const [actionError, setActionError] = useState(null);
  const { customers, names, isLoading: customersLoading } = useCustomers();

  const {
    data: wallets = [],
    isLoading: loading,
    error: queryError,
    refetch,
  } = useQuery({
    queryKey: ["wallets"],
    queryFn: async () => (await api.getWallets({ limit: WALLET_LIMIT })).data.data || [],
    placeholderData: (prev) => prev,
  });
  const error = queryError
    ? errorMessage(queryError, "Failed to load wallets")
    : null;
  const invalidateWallets = () => queryClient.invalidateQueries({ queryKey: ["wallets"] });
  // At the hard cap there may be wallets this view can't reach (no offset).
  const truncated = wallets.length >= WALLET_LIMIT;

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    if (!q) return wallets;
    return wallets.filter(
      (w) =>
        w.customer_id.toLowerCase().includes(q) ||
        (names[w.customer_id] || "").toLowerCase().includes(q) ||
        w.currency.toLowerCase().includes(q)
    );
  }, [wallets, search, names]);
  // A new search OR a sort change starts back at page 1 (URL-safe: separate
  // tick, skips mount). pagedWallets is computed after `columns`, over the
  // sorted full set.
  useResetPageOnChange(setPage, [search, sortKey]);

  const createMutation = useMutation({
    mutationFn: () => api.createWallet(createForm),
    onSuccess: () => {
      setCreateOpen(false);
      setCreateForm({ customer_id: "", currency: "INR" });
      invalidateWallets();
    },
    onError: (err) =>
      setActionError(errorMessage(err, "Failed to create wallet")),
  });
  const creating = createMutation.isPending;
  const submitCreate = () => {
    setActionError(null);
    createMutation.mutate();
  };

  const topUpMutation = useMutation({
    mutationFn: () =>
      api.topUpWallet(topUpWallet.id, {
        amount: toMinorUnits(topUpForm.amount, topUpWallet.currency),
        source: topUpForm.source,
      }),
    onSuccess: () => {
      setTopUpWallet(null);
      setTopUpForm({ amount: "", source: "manual" });
      invalidateWallets();
    },
    onError: (err) => setActionError(errorMessage(err, "Top-up failed")),
  });
  const submitTopUp = () => {
    setActionError(null);
    topUpMutation.mutate();
  };

  const openAutoRecharge = (wallet) => {
    setActionError(null);
    setAutoWallet(wallet);
    setAutoForm({
      threshold: wallet.auto_recharge_threshold ? String(fromMinorUnits(wallet.auto_recharge_threshold, wallet.currency)) : "",
      amount: wallet.auto_recharge_amount ? String(fromMinorUnits(wallet.auto_recharge_amount, wallet.currency)) : "",
    });
  };

  // Backend requires threshold+amount together (both positive) or both null to clear.
  const autoMutation = useMutation({
    mutationFn: (disable) =>
      api.setWalletAutoRecharge(
        autoWallet.id,
        disable
          ? { auto_recharge_threshold: null, auto_recharge_amount: null }
          : {
              auto_recharge_threshold: toMinorUnits(autoForm.threshold, autoWallet.currency),
              auto_recharge_amount: toMinorUnits(autoForm.amount, autoWallet.currency),
            }
      ),
    onSuccess: () => {
      setAutoWallet(null);
      invalidateWallets();
    },
    onError: (err) =>
      setActionError(errorMessage(err, "Failed to update auto-recharge")),
  });
  const submitAutoRecharge = (disable = false) => {
    setActionError(null);
    autoMutation.mutate(disable);
  };

  // Closing settles the wallet: paid balance is refunded to the customer,
  // promotional balance is forfeited. Irreversible, so it goes through a
  // ConfirmDialog and the settlement result is surfaced afterward.
  const closeMutation = useMutation({
    mutationFn: () => api.closeWallet(closingWallet.id),
    onSuccess: (res) => {
      const { refunded = 0, forfeited = 0 } = res.data?.data || {};
      setCloseResult({ currency: closingWallet.currency, refunded, forfeited });
      setClosingWallet(null);
      invalidateWallets();
    },
    onError: (err) => {
      const msg = errorMessage(err, "Failed to close wallet");
      setActionError(msg);
      toast.error(msg);
    },
  });
  const closing = closeMutation.isPending;
  const submitClose = () => {
    if (!closingWallet) return;
    setActionError(null);
    closeMutation.mutate();
  };

  const columns = [
    {
      key: "customer",
      header: "Customer",
      sortable: true,
      sortValue: (w) => names[w.customer_id] || w.customer_id || "",
      // First cell of an onRowClick table — DataTable wraps it in the row's
      // activation <button>, so the name must not nest its own link.
      cell: (w) =>
        customersLoading && !names[w.customer_id] ? (
          <span className="text-muted-foreground">—</span>
        ) : (
          <CustomerName id={w.customer_id} names={names} link={false} />
        ),
    },
    {
      key: "balance",
      header: "Balance",
      sortable: true,
      // Minor units; cross-currency ordering compares raw minor amounts (same
      // caveat as the Invoices amount sort). Single-currency tenants sort exactly.
      sortValue: (w) => w.balance,
      cell: (w) => (
        <span className="tabular-nums font-medium text-foreground">
          {fmtMoney(w.balance, w.currency)}
        </span>
      ),
    },
    {
      key: "auto",
      header: "Auto-recharge",
      cell: (w) =>
        w.auto_recharge_threshold ? (
          <Badge variant="success">
            below {fmtMoney(w.auto_recharge_threshold, w.currency)} → +
            {fmtMoney(w.auto_recharge_amount, w.currency)}
          </Badge>
        ) : (
          <span className="text-muted-foreground">off</span>
        ),
    },
    {
      key: "actions",
      header: "",
      align: "right",
      cell: (w) =>
        w.closed_at ? (
          <div className="flex justify-end">
            <Badge variant="neutral">Closed</Badge>
          </div>
        ) : (
          <div className="flex justify-end gap-2">
            <Button
              size="sm"
              variant="ghost"
              onClick={(e) => {
                e.stopPropagation();
                openAutoRecharge(w);
              }}
            >
              Auto-recharge
            </Button>
            <Button
              size="sm"
              variant="outline"
              onClick={(e) => {
                e.stopPropagation();
                setTopUpWallet(w);
              }}
            >
              Top up
            </Button>
            <Button
              size="sm"
              variant="ghost"
              className="text-destructive hover:text-destructive"
              onClick={(e) => {
                e.stopPropagation();
                setActionError(null);
                setClosingWallet(w);
              }}
            >
              Close
            </Button>
          </div>
        ),
    },
  ];

  // Sort the full filtered set, THEN paginate (ordering spans everything).
  const pagedWallets = pageSlice(sortRows(filtered, sort, columns), page);

  return (
    <div>
      <PageHeader
        title="Wallets"
        description="Prepaid balances drained before credit notes and the payment gateway."
        actions={
          <Button onClick={() => setCreateOpen(true)}>
            <Plus className="h-4 w-4" />
            Create wallet
          </Button>
        }
      />

      {truncated && (
        <ListNotice>
          Showing the first {WALLET_LIMIT.toLocaleString()} wallets — the maximum
          this view can load. Use the API for the complete set.
        </ListNotice>
      )}

      <DataTable
        columns={columns}
        data={pagedWallets}
        sort={sort}
        onSortChange={onSortChange}
        loading={loading}
        error={error}
        onRetry={refetch}
        onRowClick={(w) => navigate(`/wallets/${w.id}`)}
        search={{ value: search, onChange: setSearch, placeholder: "Search by customer or currency..." }}
        empty={{
          icon: Wallet2,
          title: "No wallets yet",
          description: "Create a wallet to hold prepaid balance for a customer.",
          action: (
            <Button onClick={() => setCreateOpen(true)}>
              <Plus className="h-4 w-4" />
              Create wallet
            </Button>
          ),
        }}
        pagination={{
          page,
          pageSize: LIST_PAGE_SIZE,
          total: filtered.length,
          onPageChange: setPage,
        }}
      />

      {/* Create wallet */}
      <FormSheet
        open={createOpen}
        onOpenChange={setCreateOpen}
        title="Create wallet"
        description="A prepaid balance drained before credit notes and the payment gateway."
        onSubmit={submitCreate}
        submitLabel="Create wallet"
        busyLabel="Creating…"
        busy={creating}
        canSubmit={Boolean(createForm.customer_id)}
        dirty={Boolean(createForm.customer_id)}
        error={actionError}
      >
        <div>
          <Label htmlFor="wallet-customer">Customer</Label>
          <CustomerSelect
            id="wallet-customer"
            value={createForm.customer_id}
            onChange={(v) => setCreateForm({ ...createForm, customer_id: v })}
            customers={customers}
          />
        </div>
        <div>
          <Label htmlFor="currency">Currency</Label>
          <Input id="currency"
            value={createForm.currency}
            onChange={(e) =>
              setCreateForm({ ...createForm, currency: e.target.value.toUpperCase() })
            }
            maxLength={3}
          />
        </div>
      </FormSheet>

      {/* Top up */}
      <Dialog open={!!topUpWallet} onOpenChange={(open) => !open && setTopUpWallet(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Top up wallet</DialogTitle>
          </DialogHeader>
          <div className="space-y-3">
            <div>
              <Label htmlFor="amount">Amount ({topUpWallet?.currency})</Label>
              <Input id="amount"
                type="number"
                min={currencyStep(topUpWallet?.currency)}
                step={currencyStep(topUpWallet?.currency)}
                value={topUpForm.amount}
                onChange={(e) => setTopUpForm({ ...topUpForm, amount: e.target.value })}
                placeholder="5000.00"
              />
            </div>
            <div>
              <Label htmlFor="source">Source</Label>
              <Select
                value={topUpForm.source}
                onValueChange={(v) => setTopUpForm({ ...topUpForm, source: v })}
              >
                <SelectTrigger id="source">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="manual">Manual (money received)</SelectItem>
                  <SelectItem value="promotional">Promotional credit</SelectItem>
                </SelectContent>
              </Select>
            </div>
            {actionError && <p className="text-sm text-destructive">{actionError}</p>}
          </div>
          <DialogFooter>
            <Button onClick={submitTopUp} disabled={!topUpForm.amount || topUpMutation.isPending}>
              {topUpMutation.isPending ? "Topping up…" : "Top up"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Auto-recharge */}
      <Dialog open={!!autoWallet} onOpenChange={(open) => !open && setAutoWallet(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Auto-recharge</DialogTitle>
          </DialogHeader>
          <div className="space-y-3">
            <p className="text-sm text-muted-foreground">
              When the balance falls below the threshold, the wallet is automatically
              topped up by the recharge amount using the customer&apos;s saved payment method.
            </p>
            <div>
              <Label htmlFor="threshold">Threshold ({autoWallet?.currency})</Label>
              <Input id="threshold"
                type="number"
                min={currencyStep(autoWallet?.currency)}
                step={currencyStep(autoWallet?.currency)}
                value={autoForm.threshold}
                onChange={(e) => setAutoForm({ ...autoForm, threshold: e.target.value })}
                placeholder="1000.00"
              />
            </div>
            <div>
              <Label htmlFor="recharge-amount">Recharge amount ({autoWallet?.currency})</Label>
              <Input id="recharge-amount"
                type="number"
                min={currencyStep(autoWallet?.currency)}
                step={currencyStep(autoWallet?.currency)}
                value={autoForm.amount}
                onChange={(e) => setAutoForm({ ...autoForm, amount: e.target.value })}
                placeholder="5000.00"
              />
            </div>
            {actionError && <p className="text-sm text-destructive">{actionError}</p>}
          </div>
          <DialogFooter className="sm:justify-between">
            {autoWallet?.auto_recharge_threshold ? (
              <Button
                variant="ghost"
                className="text-destructive hover:text-destructive"
                onClick={() => submitAutoRecharge(true)}
                disabled={autoMutation.isPending}
              >
                Disable
              </Button>
            ) : (
              <span />
            )}
            <Button
              onClick={() => submitAutoRecharge(false)}
              disabled={!autoForm.threshold || !autoForm.amount || autoMutation.isPending}
            >
              {autoMutation.isPending ? "Saving…" : "Save"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Close wallet — irreversible settlement */}
      <ConfirmDialog
        open={!!closingWallet}
        onOpenChange={(open) => !open && setClosingWallet(null)}
        title="Close this wallet?"
        description={
          closingWallet
            ? `The remaining ${fmtMoney(closingWallet.balance, closingWallet.currency)} will be settled: paid balance is refunded to the customer, promotional balance is forfeited. This can't be undone.`
            : ""
        }
        confirmLabel="Close wallet"
        destructive
        busy={closing}
        onConfirm={submitClose}
      />

      {/* Settlement result */}
      <Dialog open={!!closeResult} onOpenChange={(open) => !open && setCloseResult(null)}>
        <DialogContent className="sm:max-w-sm">
          <DialogHeader>
            <DialogTitle>Wallet closed</DialogTitle>
          </DialogHeader>
          <div className="space-y-2 text-sm">
            <div className="flex items-center justify-between">
              <span className="text-muted-foreground">Refunded to customer</span>
              <span className="tabular-nums font-medium">
                {fmtMoney(closeResult?.refunded || 0, closeResult?.currency || "")}
              </span>
            </div>
            <div className="flex items-center justify-between">
              <span className="text-muted-foreground">Promotional forfeited</span>
              <span className="tabular-nums font-medium">
                {fmtMoney(closeResult?.forfeited || 0, closeResult?.currency || "")}
              </span>
            </div>
          </div>
          <DialogFooter>
            <Button onClick={() => setCloseResult(null)}>Done</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
};

export default Wallets;
