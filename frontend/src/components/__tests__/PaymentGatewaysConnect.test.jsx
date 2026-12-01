import { render, screen, fireEvent } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import PaymentGateways from "../PaymentGateways";

vi.mock("../../lib/api", async (importOriginal) => ({
  ...(await importOriginal()),
  endpoints: {
    getGatewayConnections: vi.fn(() => Promise.resolve({ data: { data: { connections: [], vault_ready: true } } })),
  },
}));

describe("PaymentGateways connect form", () => {
  it("shows key prefixes for the selected mode", async () => {
    render(<PaymentGateways />);
    fireEvent.click((await screen.findAllByRole("button", { name: "Connect" }))[0]);

    expect(screen.getByPlaceholderText("pk_test_…")).toBeInTheDocument();
    expect(screen.getByPlaceholderText("sk_test_…")).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText("Mode"), { target: { value: "live" } });
    expect(screen.getByPlaceholderText("pk_live_…")).toBeInTheDocument();
    expect(screen.getByPlaceholderText("sk_live_…")).toBeInTheDocument();
  });
});
