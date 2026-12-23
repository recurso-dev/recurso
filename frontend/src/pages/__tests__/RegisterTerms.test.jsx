import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, it, expect, vi, afterEach } from "vitest";

vi.mock("@/auth/AuthProvider", () => ({ useAuth: () => ({ registerAccount: vi.fn() }) }));

const renderRegister = async () => {
  const { default: Register } = await import("../Register");
  render(<MemoryRouter><Register /></MemoryRouter>);
};

describe("Register terms agreement", () => {
  afterEach(() => {
    vi.unstubAllEnvs();
    vi.resetModules();
  });

  it("does not ask for agreement to terms that aren't published", async () => {
    vi.stubEnv("VITE_TERMS_URL", "");
    vi.stubEnv("VITE_PRIVACY_URL", "");
    await renderRegister();
    expect(screen.queryByRole("checkbox", { name: /agree/i })).toBeNull();
  });

  it("links the published terms and requires agreement", async () => {
    vi.stubEnv("VITE_TERMS_URL", "https://recurso.dev/terms");
    vi.stubEnv("VITE_PRIVACY_URL", "https://recurso.dev/privacy");
    await renderRegister();
    expect(screen.getByRole("checkbox", { name: /agree/i })).toBeRequired();
    expect(screen.getByRole("link", { name: "Terms" })).toHaveAttribute("href", "https://recurso.dev/terms");
    expect(screen.getByRole("link", { name: "Privacy Policy" })).toHaveAttribute("href", "https://recurso.dev/privacy");
  });
});
