import { createHmac, timingSafeEqual } from "node:crypto";
import { NextResponse } from "next/server";

// Mirrors `verifyWebhookSignature` from `recurso-node` (re-exported once the
// next npm release after 1.2.0 ships). Keep the starter dependency-free while
// verifying against the raw request body with a constant-time comparison.
function verifyWebhookSignature(
  secret: string,
  rawBody: string,
  signature: string,
): boolean {
  const trimmed = signature.trim();
  if (!secret || !trimmed) return false;
  if (!/^[0-9a-fA-F]+$/.test(trimmed) || trimmed.length % 2 !== 0) return false;
  const got = Buffer.from(trimmed, "hex");
  const want = createHmac("sha256", secret).update(rawBody).digest();
  if (got.length !== want.length) return false;
  return timingSafeEqual(got, want);
}

export async function POST(req: Request) {
  const secret = process.env.RECURSO_WEBHOOK_SECRET ?? "";
  if (!secret) {
    return NextResponse.json(
      { error: "RECURSO_WEBHOOK_SECRET is not configured" },
      { status: 503 },
    );
  }

  // Always read the raw text body before parsing JSON so the HMAC matches.
  const rawBody = await req.text();
  const signature = req.headers.get("x-recurso-signature") ?? "";
  if (!verifyWebhookSignature(secret, rawBody, signature)) {
    return NextResponse.json({ error: "invalid signature" }, { status: 401 });
  }

  let event: { id?: string; type?: string; data?: unknown };
  try {
    event = JSON.parse(rawBody);
  } catch {
    return NextResponse.json({ error: "invalid JSON" }, { status: 400 });
  }

  // Replace this switch with your application's idempotent event handling
  // (e.g. persist `event.id` to avoid processing redeliveries twice).
  switch (event.type) {
    case "invoice.paid":
    case "invoice.payment_failed":
    case "subscription.canceled":
      console.info("[recurso webhook]", event.type, event.id);
      break;
    default:
      break;
  }

  return NextResponse.json({ received: true });
}
