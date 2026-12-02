import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, it, expect, vi } from "vitest";
import PortalDashboard from "../PortalDashboard";

const json = (body) => Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(body) });

const renderWithProfile = (profile) => {
  global.fetch = vi.fn((url) =>
    url.includes("/portal/api/profile") ? json(profile) : json({ data: [] })
  );
  render(<MemoryRouter><PortalDashboard /></MemoryRouter>);
};

describe("PortalDashboard referral card", () => {
  it("is hidden until the seller issues a code", async () => {
    renderWithProfile({ name: "Buyer", email: "b@example.com" });
    expect(await screen.findByText("Billing Portal")).toBeInTheDocument();
    expect(screen.queryByText(/refer & earn/i)).toBeNull();
    expect(screen.queryByText(/generating code/i)).toBeNull();
  });

  it("shows an issued code", async () => {
    renderWithProfile({ name: "Buyer", email: "b@example.com", referral_code: "BUY-1A2B" });
    expect(await screen.findByText("BUY-1A2B")).toBeInTheDocument();
  });
});
