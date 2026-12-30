import { render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { describe, it, expect, vi, beforeEach } from "vitest";
import TrialBalance from "../TrialBalance";
import { endpoints } from "../../lib/api";

vi.mock("../../lib/api", () => ({
  endpoints: {
    getTrialBalance: vi.fn(),
    exportGeneralLedger: vi.fn(),
  },
}));
vi.mock("@/components/ui/sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
// The scope selector fetches entities; stub it out — it's not under test here.
vi.mock("@/components/patterns/ReportScopeSelect", () => ({
  ReportScopeSelect: () => <div data-testid="scope-select" />,
}));

const balanced = {
  balanced: true,
  reporting_currency: "USD",
  total_debits: 1000000,
  total_credits: 1000000,
  lines: [
    { account_id: "a1", code: 1000, name: "Cash", type: "asset", debits: 1000000, credits: 0, balance: 1000000 },
    { account_id: "a2", code: 4000, name: "Revenue", type: "revenue", debits: 0, credits: 1000000, balance: -1000000 },
  ],
};

const wrapper = ({ children }) => (
  <MemoryRouter><QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
    {children}
  </QueryClientProvider></MemoryRouter>
);

describe("TrialBalance page", () => {
  beforeEach(() => vi.clearAllMocks());

  it("shows the balanced invariant and totals when books balance", async () => {
    endpoints.getTrialBalance.mockResolvedValue({ data: { data: balanced } });
    render(<TrialBalance />, { wrapper });
    await waitFor(() => expect(screen.getByText(/Books balance/i)).toBeInTheDocument());
    expect(screen.getByText("Total debits")).toBeInTheDocument();
    expect(screen.getByText("Total credits")).toBeInTheDocument();
    expect(screen.getByText("Balanced")).toBeInTheDocument();
    const totalsRow = screen.getByText("Totals").closest("tr");
    expect(within(totalsRow).getByText("$0.00")).toBeInTheDocument();
  });

  it("flags an out-of-balance trial balance", async () => {
    endpoints.getTrialBalance.mockResolvedValue({
      data: { data: { ...balanced, balanced: false, total_credits: 900000 } },
    });
    render(<TrialBalance />, { wrapper });
    await waitFor(() => expect(screen.getByText(/Out of balance/i)).toBeInTheDocument());
    expect(screen.getByText("Unbalanced")).toBeInTheDocument();
  });
});
