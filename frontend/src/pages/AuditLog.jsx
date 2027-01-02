import { useState } from "react";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { ShieldCheck, Copy } from "lucide-react";
import { toast } from "sonner";

import { endpoints as api } from "../lib/api";
import { useUrlState, useResetPageOnChange } from "@/lib/useUrlState";
import { PageHeader } from "@/components/patterns/PageHeader";
import { DataTable } from "@/components/patterns/DataTable";
import { Badge } from "@/components/ui/badge";
import { CopyableId } from "@/components/ui/copyable-id";
import { Input } from "@/components/ui/input";
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Overline } from "@/components/ui/overline";

const PAGE_SIZE = 100;

// Actions are stored as "METHOD /v1/route/:id". Split so the verb can be a
// colored badge and the route stays scannable.
const splitAction = (action) => {
  const [method, ...rest] = String(action || "").split(" ");
  return { method, path: rest.join(" ") };
};

const METHOD_VARIANT = {
  POST: "success",
  PUT: "info",
  PATCH: "info",
  DELETE: "destructive",
};
const methodVariant = (m) => METHOD_VARIANT[m] || "neutral";

const fmtWhen = (x) => {
  if (!x) return "—";
  const d = new Date(x);
  return Number.isNaN(d.getTime())
    ? "—"
    : d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "medium" });
};

const copyText = async (v, label) => {
  try {
    await navigator.clipboard.writeText(v);
    toast.success(`${label} copied.`);
  } catch {
    toast.error("Couldn't copy to clipboard.");
  }
};

const Field = ({ label, children, span }) => (
  <div className={span ? "col-span-2" : undefined}>
    <Overline as="dt">
      {label}
    </Overline>
    <dd className="mt-0.5 text-sm text-foreground">{children}</dd>
  </div>
);

// Pretty-print a stored request body if it's JSON; otherwise show it verbatim.
const prettyBody = (body) => {
  if (!body) return null;
  try {
    return JSON.stringify(JSON.parse(body), null, 2);
  } catch {
    return body;
  }
};

// Append-only audit trail (Lago-parity C2): every successful config-grade
// mutation, immutable at the database level. Click a row to inspect the full
// actor, IDs, and the exact request payload that changed.
const AuditLog = () => {
  // List state in the URL so returning from a detail restores filters + page
  // (useUrlState); page is 1-based here to match every other list.
  const [entityFilter, setEntityFilter] = useUrlState("entity", "");
  const [from, setFrom] = useUrlState("from", "");
  const [to, setTo] = useUrlState("to", "");
  const [page, setPage] = useUrlState("page", 1, { parse: Number });
  const [selected, setSelected] = useState(null);

  // Each filter+page combination is its own cache entry; placeholderData keeps
  // the current rows visible while the next page loads.
  const {
    data: logs = [],
    isLoading: loading,
    error: queryError,
    refetch,
  } = useQuery({
    queryKey: ["audit-logs", { entityFilter, from, to, page }],
    queryFn: async () => {
      const params = { limit: PAGE_SIZE, offset: (page - 1) * PAGE_SIZE };
      if (entityFilter) params.entity_type = entityFilter;
      if (from) {
        const d = new Date(`${from}T00:00:00`);
        if (!Number.isNaN(d.getTime())) params.from = d.toISOString();
      }
      if (to) {
        const d = new Date(`${to}T23:59:59`);
        if (!Number.isNaN(d.getTime())) params.to = d.toISOString();
      }
      return (await api.getAuditLogs(params)).data.data || [];
    },
    placeholderData: keepPreviousData,
  });
  const error = queryError
    ? queryError?.response?.data?.error?.message ||
      queryError?.message ||
      "Failed to load audit trail"
    : null;

  // Reset to the first page whenever a filter changes (URL-safe: separate tick,
  // skips mount so a page restored from the URL survives).
  useResetPageOnChange(setPage, [entityFilter, from, to]);

  const entityTypes = [...new Set(logs.map((l) => l.entity_type))].sort();

  const columns = [
    {
      key: "when",
      header: "When",
      headerClassName: "whitespace-nowrap",
      className: "whitespace-nowrap",
      cell: (l) => (
        <span className="whitespace-nowrap text-xs text-muted-foreground">{fmtWhen(l.created_at)}</span>
      ),
    },
    {
      key: "actor",
      header: "Actor",
      headerClassName: "whitespace-nowrap",
      className: "whitespace-nowrap",
      cell: (l) =>
        l.actor === "api_key" ? (
          <Badge variant="neutral">API key</Badge>
        ) : (
          <span className="font-mono text-xs">{String(l.actor).slice(0, 8)}…</span>
        ),
    },
    {
      // Flexible column: the verb + route absorbs the remaining width so the
      // table reads as a full record, not a few stranded cells.
      key: "action",
      header: "Action",
      className: "w-full",
      headerClassName: "w-full",
      cell: (l) => {
        const { method, path } = splitAction(l.action);
        return (
          <span className="flex items-center gap-2">
            <Badge variant={methodVariant(method)} className="font-mono text-[10px]">
              {method}
            </Badge>
            <span className="truncate font-mono text-xs text-foreground">{path}</span>
          </span>
        );
      },
    },
    {
      key: "entity",
      header: "Entity",
      headerClassName: "whitespace-nowrap",
      className: "whitespace-nowrap",
      cell: (l) => (
        <span className="text-xs text-muted-foreground">
          {l.entity_type}
          {l.entity_id ? ` · ${l.entity_id.slice(0, 8)}…` : ""}
        </span>
      ),
    },
    {
      key: "status",
      header: "Status",
      headerClassName: "whitespace-nowrap",
      className: "whitespace-nowrap",
      cell: (l) => <Badge variant={l.status < 300 ? "success" : "destructive"}>{l.status}</Badge>,
    },
  ];

  const filtered = Boolean(entityFilter || from || to);
  const body = selected ? prettyBody(selected.request_body) : null;

  return (
    <div>
      <PageHeader
        title="Audit Log"
        description="Every configuration change, immutably recorded. Updates and deletes are rejected at the database. Click a row to see who changed what."
      />

      <DataTable
        columns={columns}
        data={logs}
        loading={loading}
        error={error}
        onRetry={refetch}
        onRowClick={setSelected}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <select
              className="rounded-md border border-border bg-white px-3 py-1.5 text-sm"
              value={entityFilter}
              onChange={(e) => setEntityFilter(e.target.value)}
              aria-label="Entity type"
            >
              <option value="">All entities</option>
              {entityTypes.map((t) => (
                <option key={t} value={t}>
                  {t}
                </option>
              ))}
            </select>
            <Input
              type="date"
              value={from}
              onChange={(e) => setFrom(e.target.value)}
              className="w-40"
              aria-label="From date"
            />
            <span className="text-sm text-muted-foreground">to</span>
            <Input
              type="date"
              value={to}
              onChange={(e) => setTo(e.target.value)}
              className="w-40"
              aria-label="To date"
            />
          </div>
        }
        pagination={{
          page,
          onPrev: () => setPage((p) => Math.max(1, p - 1)),
          onNext: () => setPage((p) => p + 1),
          hasNext: logs.length === PAGE_SIZE,
        }}
        empty={{
          icon: ShieldCheck,
          title: page > 1 || filtered ? "No entries match these filters" : "No audit entries yet",
          description: "Config-grade mutations (plans, metrics, wallets, webhooks, team, ...) appear here.",
        }}
      />

      <Sheet open={!!selected} onOpenChange={(o) => !o && setSelected(null)}>
        <SheetContent className="overflow-y-auto sm:max-w-md">
          {selected && (
            <>
              <SheetHeader>
                <SheetTitle className="flex items-center gap-2">
                  <Badge
                    variant={methodVariant(splitAction(selected.action).method)}
                    className="font-mono text-[10px]"
                  >
                    {splitAction(selected.action).method}
                  </Badge>
                  <span className="truncate font-mono text-sm">
                    {splitAction(selected.action).path}
                  </span>
                </SheetTitle>
              </SheetHeader>

              <div className="mt-4 space-y-5">
                <dl className="grid grid-cols-2 gap-x-4 gap-y-3 rounded-lg border border-border bg-muted/20 p-3">
                  <Field label="When" span>
                    {fmtWhen(selected.created_at)}
                  </Field>
                  <Field label="Status">
                    <Badge variant={selected.status < 300 ? "success" : "destructive"}>
                      {selected.status}
                    </Badge>
                  </Field>
                  <Field label="Actor">
                    {selected.actor === "api_key" ? (
                      <Badge variant="neutral">API key</Badge>
                    ) : (
                      <CopyableId value={selected.actor} label="actor id" full />
                    )}
                  </Field>
                  <Field label="Entity">
                    <span className="capitalize">{selected.entity_type || "—"}</span>
                  </Field>
                  {selected.entity_id ? (
                    <Field label="Entity ID">
                      <CopyableId value={selected.entity_id} label="entity id" full />
                    </Field>
                  ) : (
                    <Field label="Entity ID">
                      <span className="text-muted-foreground">—</span>
                    </Field>
                  )}
                  {selected.ip && (
                    <Field label="IP address" span>
                      <span className="font-mono text-xs">{selected.ip}</span>
                    </Field>
                  )}
                  <Field label="Audit ID" span>
                    <CopyableId value={selected.id} label="audit id" full />
                  </Field>
                </dl>

                <div>
                  <div className="mb-1 flex items-center justify-between">
                    <span className="text-xs font-medium text-foreground">Request payload</span>
                    {body && (
                      <button
                        type="button"
                        onClick={() => copyText(body, "Payload")}
                        className="inline-flex items-center gap-1 text-xs text-muted-foreground transition-colors hover:text-foreground"
                      >
                        <Copy className="h-3 w-3" /> Copy
                      </button>
                    )}
                  </div>
                  {body ? (
                    <pre className="max-h-72 overflow-auto rounded-md border border-border bg-muted/40 p-3 text-xs">
                      {body}
                    </pre>
                  ) : (
                    <p className="rounded-md border border-dashed border-border p-3 text-xs text-muted-foreground">
                      No request payload was recorded for this action (e.g. a body-less
                      action such as send or convert).
                    </p>
                  )}
                </div>
              </div>
            </>
          )}
        </SheetContent>
      </Sheet>
    </div>
  );
};

export default AuditLog;
