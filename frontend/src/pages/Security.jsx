import { useEffect, useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { QRCodeSVG } from "qrcode.react";
import {
  ShieldCheck,
  ShieldOff,
  Smartphone,
  Monitor,
  Copy,
  Check,
  KeyRound,
  Loader2,
  LogOut,
  Trash2,
  AlertTriangle,
} from "lucide-react";

import { endpoints } from "@/lib/api";
import { useAuth } from "@/auth/AuthProvider";
import { toast } from "@/components/ui/sonner";
import { Textarea } from "@/components/ui/textarea";
import { PageHeader } from "@/components/patterns/PageHeader";
import { FormField } from "@/components/patterns/FormField";
import { ConfirmDialog } from "@/components/ui/confirm-dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Badge } from "@/components/ui/badge";
import { formatDate } from "@/lib/utils";
import { Overline } from "@/components/ui/overline";
import {
  Card,
  CardContent,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";

// A raw user-agent is unreadable and wide enough to force the table into
// horizontal clipping. Reduce it to "Browser · OS"; the full string stays
// available as a tooltip.
function describeUserAgent(ua) {
  if (!ua) return "Unknown device";
  const browser = ua.includes("Edg/") ? "Edge"
    : ua.includes("OPR/") || ua.includes("Opera") ? "Opera"
    : ua.includes("Chrome/") ? "Chrome"
    : ua.includes("Firefox/") ? "Firefox"
    : ua.includes("Safari/") ? "Safari"
    : "Browser";
  const os = ua.includes("Mac OS X") ? "macOS"
    : ua.includes("Windows") ? "Windows"
    : ua.includes("Android") ? "Android"
    : ua.includes("iPhone") || ua.includes("iPad") ? "iOS"
    : ua.includes("Linux") ? "Linux"
    : "";
  return os ? `${browser} · ${os}` : browser;
}

function CopyButton({ value, label = "Copy" }) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(value);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      toast.error("Couldn't copy to clipboard.");
    }
  };
  return (
    <Button variant="outline" size="sm" onClick={copy} type="button">
      {copied ? <Check className="h-4 w-4" /> : <Copy className="h-4 w-4" />}
      {copied ? "Copied" : label}
    </Button>
  );
}

function MfaSection() {
  const { user } = useAuth();
  // We can't always tell MFA state from /auth/me, so we track it locally and
  // seed from the user object when the field is present.
  const [enabled, setEnabled] = useState(!!user?.mfa_enabled);

  const [setup, setSetup] = useState(null); // { secret, otpauth_url }
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [backupCodes, setBackupCodes] = useState(null); // shown once
  const [disabling, setDisabling] = useState(false);
  const [disableCode, setDisableCode] = useState("");

  const startSetup = async () => {
    setBusy(true);
    try {
      const res = await endpoints.mfaSetup();
      setSetup(res.data);
      setCode("");
    } catch {
      toast.error("Could not start MFA setup.");
    } finally {
      setBusy(false);
    }
  };

  const verify = async (e) => {
    e.preventDefault();
    setBusy(true);
    try {
      const res = await endpoints.mfaVerify(code);
      setBackupCodes(res.data?.backup_codes || []);
      setEnabled(true);
      setSetup(null);
      setCode("");
      toast.success("Two-factor authentication enabled.");
    } catch {
      toast.error("That code is incorrect. Try again.");
    } finally {
      setBusy(false);
    }
  };

  const disable = async (e) => {
    e.preventDefault();
    setBusy(true);
    try {
      await endpoints.mfaDisable(disableCode);
      setEnabled(false);
      setDisabling(false);
      setDisableCode("");
      setBackupCodes(null);
      toast.success("Two-factor authentication disabled.");
    } catch {
      toast.error("That code is incorrect. Try again.");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <ShieldCheck className="h-4 w-4 text-success" />
          Two-factor authentication
          {enabled && (
            <Badge variant="success" className="ml-1">
              Enabled
            </Badge>
          )}
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-5">
        {/* One-time backup codes after enabling */}
        {backupCodes ? (
          <div className="space-y-4">
            <div className="flex items-start gap-2 rounded-md border border-warning/20 bg-warning/5 p-3 text-sm text-warning">
              <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
              <p>
                Save these backup codes now. Each can be used once if you lose
                your authenticator. They won't be shown again.
              </p>
            </div>
            <div className="grid grid-cols-2 gap-2 rounded-md border border-border bg-muted p-4 font-mono text-sm">
              {backupCodes.map((c) => (
                <span key={c} className="text-foreground">
                  {c}
                </span>
              ))}
            </div>
            <div className="flex gap-2">
              <CopyButton
                value={backupCodes.join("\n")}
                label="Copy codes"
              />
              <Button
                variant="ghost"
                size="sm"
                type="button"
                onClick={() => setBackupCodes(null)}
              >
                <Check className="h-4 w-4" />
                I've saved them
              </Button>
            </div>
          </div>
        ) : setup ? (
          /* Setup flow: QR + secret + verify */
          <form onSubmit={verify} className="space-y-4">
            <p className="text-sm text-muted-foreground">
              Scan this QR code with your authenticator app (Google
              Authenticator, 1Password, Authy…), then enter the 6-digit code to
              confirm.
            </p>
            <div className="flex flex-col items-start gap-4 sm:flex-row sm:items-center">
              <div className="rounded-lg border border-border bg-white p-3">
                <QRCodeSVG value={setup.otpauth_url} size={160} />
              </div>
              <div className="space-y-2">
                <Overline as="p">
                  Or enter this key manually
                </Overline>
                <div className="flex items-center gap-2">
                  <code className="rounded bg-muted px-2 py-1 font-mono text-sm break-all">
                    {setup.secret}
                  </code>
                  <CopyButton value={setup.secret} />
                </div>
              </div>
            </div>
            <FormField label="Verification code" htmlFor="mfa-verify" required>
              <Input
                id="mfa-verify"
                inputMode="numeric"
                autoComplete="one-time-code"
                maxLength={8}
                value={code}
                onChange={(e) => setCode(e.target.value.replace(/[^0-9]/g, ""))}
                placeholder="123456"
                className="max-w-[200px] text-center font-mono tracking-[0.3em]"
              />
            </FormField>
            <div className="flex gap-2">
              <Button type="submit" disabled={busy || code.length < 6}>
                {busy ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : (
                  <ShieldCheck className="h-4 w-4" />
                )}
                Verify & enable
              </Button>
              <Button
                type="button"
                variant="ghost"
                onClick={() => {
                  setSetup(null);
                  setCode("");
                }}
              >
                Cancel
              </Button>
            </div>
          </form>
        ) : disabling ? (
          /* Disable flow: confirm with a current code */
          <form onSubmit={disable} className="space-y-4">
            <p className="text-sm text-muted-foreground">
              Enter a current authentication code to turn off two-factor
              authentication.
            </p>
            <FormField label="Authentication code" htmlFor="mfa-disable" required>
              <Input
                id="mfa-disable"
                inputMode="numeric"
                autoComplete="one-time-code"
                maxLength={8}
                value={disableCode}
                onChange={(e) =>
                  setDisableCode(e.target.value.replace(/[^0-9]/g, ""))
                }
                placeholder="123456"
                className="max-w-[200px] text-center font-mono tracking-[0.3em]"
              />
            </FormField>
            <div className="flex gap-2">
              <Button
                type="submit"
                variant="destructive"
                disabled={busy || disableCode.length < 6}
              >
                {busy ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : (
                  <ShieldOff className="h-4 w-4" />
                )}
                Disable
              </Button>
              <Button
                type="button"
                variant="ghost"
                onClick={() => {
                  setDisabling(false);
                  setDisableCode("");
                }}
              >
                Cancel
              </Button>
            </div>
          </form>
        ) : (
          /* Idle */
          <div className="space-y-4">
            <p className="text-sm text-muted-foreground">
              Add a second step to your login using a time-based code from an
              authenticator app. This keeps your account safe even if your
              password is compromised.
            </p>
            {enabled ? (
              <Button
                variant="outline"
                type="button"
                onClick={() => setDisabling(true)}
              >
                <ShieldOff className="h-4 w-4" />
                Disable two-factor authentication
              </Button>
            ) : (
              <Button type="button" onClick={startSetup} disabled={busy}>
                {busy ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : (
                  <ShieldCheck className="h-4 w-4" />
                )}
                Enable two-factor authentication
              </Button>
            )}
            {!user?.mfa_enabled && !enabled && (
              <p className="text-xs text-muted-foreground">
                Already enabled on another device? You can still start setup —
                verifying re-confirms it. To turn it off, use the disable option
                after enabling here.
              </p>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  );
}

function SessionsSection() {
  const queryClient = useQueryClient();
  const { data: sessions = [], isLoading: loading, isError: error, refetch } = useQuery({
    queryKey: ["sessions"],
    queryFn: async () => (await endpoints.getSessions()).data?.data || [],
  });
  const invalidateSessions = () => queryClient.invalidateQueries({ queryKey: ["sessions"] });

  const revokeMutation = useMutation({
    mutationFn: (id) => endpoints.revokeSession(id),
    onSuccess: () => {
      toast.success("Session revoked.");
      invalidateSessions();
    },
    onError: () => toast.error("Couldn't revoke that session."),
  });
  const revokeOthersMutation = useMutation({
    mutationFn: () => endpoints.revokeOtherSessions(),
    onSuccess: () => {
      toast.success("Signed out of all other sessions.");
      invalidateSessions();
    },
    onError: () => toast.error("Couldn't sign out other sessions."),
  });
  const working = revokeMutation.isPending || revokeOthersMutation.isPending;
  const revoke = (id) => revokeMutation.mutate(id);
  const revokeOthers = () => revokeOthersMutation.mutate();

  const hasOthers = sessions.some((s) => !s.current);

  return (
    <Card>
      <CardHeader className="flex-row items-center justify-between space-y-0">
        <CardTitle className="flex items-center gap-2 text-base">
          <Monitor className="h-4 w-4 text-muted-foreground" />
          Active sessions
        </CardTitle>
        <Button
          variant="outline"
          size="sm"
          type="button"
          onClick={revokeOthers}
          disabled={working || !hasOthers}
        >
          <LogOut className="h-4 w-4" />
          Log out all other sessions
        </Button>
      </CardHeader>
      <CardContent>
        {loading ? (
          <div className="flex items-center gap-2 py-6 text-sm text-muted-foreground">
            <Loader2 className="h-4 w-4 animate-spin" />
            Loading sessions…
          </div>
        ) : error ? (
          <p className="py-6 text-sm text-destructive">
            Couldn't load your sessions.{" "}
            <button
              type="button"
              onClick={() => refetch()}
              className="font-medium underline"
            >
              Retry
            </button>
          </p>
        ) : sessions.length === 0 ? (
          <p className="py-6 text-sm text-muted-foreground">
            No active sessions found.
          </p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Device</TableHead>
                <TableHead>Started</TableHead>
                <TableHead>Expires</TableHead>
                <TableHead className="text-right">Actions</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {sessions.map((s) => (
                <TableRow key={s.id}>
                  <TableCell>
                    <div className="flex items-center gap-2">
                      <Smartphone className="h-4 w-4 shrink-0 text-muted-foreground" />
                      <span className="truncate text-sm text-foreground" title={s.user_agent || undefined}>
                        {describeUserAgent(s.user_agent)}
                      </span>
                      {s.current && (
                        <Badge variant="success">This device</Badge>
                      )}
                    </div>
                  </TableCell>
                  <TableCell className="text-sm text-muted-foreground">
                    {formatDate(s.created_at)}
                  </TableCell>
                  <TableCell className="text-sm text-muted-foreground">
                    {formatDate(s.expires_at)}
                  </TableCell>
                  <TableCell className="text-right">
                    {s.current ? (
                      <span className="text-xs text-muted-foreground">
                        Current
                      </span>
                    ) : (
                      <Button
                        variant="ghost"
                        size="sm"
                        type="button"
                        onClick={() => revoke(s.id)}
                        disabled={working}
                      >
                        <Trash2 className="h-4 w-4" />
                        Revoke
                      </Button>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  );
}

function SSOSection() {
  const [conn, setConn] = useState(null);
  const [confirmRemove, setConfirmRemove] = useState(false);
  const [form, setForm] = useState({
    idp_entity_id: "",
    idp_sso_url: "",
    idp_certificate: "",
    enabled: false,
  });

  const apply = (c) => {
    setConn(c);
    setForm({
      idp_entity_id: c?.idp_entity_id || "",
      idp_sso_url: c?.idp_sso_url || "",
      idp_certificate: c?.idp_certificate || "",
      enabled: !!c?.enabled,
    });
  };

  // 404 = not configured yet; return null so React Query treats it as empty
  // instead of erroring and retrying (eliminates duplicate 404 requests).
  const { data, isLoading: loading } = useQuery({
    queryKey: ["sso-connection"],
    queryFn: async () => {
      try {
        const res = await endpoints.getSSOConnection();
        return res.data?.data || res.data || null;
      } catch (err) {
        if (err?.response?.status === 404) return null;
        throw err;
      }
    },
    retry: (count, err) => err?.response?.status !== 404 && count < 1,
  });
  useEffect(() => {
    if (data) apply(data);
  }, [data]);

  const saveMutation = useMutation({
    mutationFn: (payload) => endpoints.updateSSOConnection(payload),
    onSuccess: (res) => {
      apply(res.data?.data || res.data);
      toast.success("SSO connection saved.");
    },
    onError: (err) =>
      toast.error(err?.response?.data?.error?.message || "Couldn't save the SSO connection."),
  });
  const removeMutation = useMutation({
    mutationFn: () => endpoints.deleteSSOConnection(),
    onSuccess: () => {
      apply(null);
      toast.success("SSO connection removed.");
    },
    onError: () => toast.error("Couldn't remove the SSO connection."),
  });
  const saving = saveMutation.isPending || removeMutation.isPending;

  const save = (e) => {
    e.preventDefault();
    saveMutation.mutate(form);
  };

  const remove = () => {
    setConfirmRemove(false);
    removeMutation.mutate();
  };

  return (
    <>
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <KeyRound className="h-4 w-4 text-muted-foreground" />
          Single sign-on (SAML)
          {conn?.enabled && (
            <Badge variant="success" className="ml-1">
              Enabled
            </Badge>
          )}
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-5">
        <p className="text-sm text-muted-foreground">
          Let your team sign in through your identity provider (Okta, Azure AD,
          Google Workspace). Users must already exist in this workspace — SSO
          matches them by email.
        </p>

        {loading ? (
          <div className="flex items-center gap-2 py-4 text-sm text-muted-foreground">
            <Loader2 className="h-4 w-4 animate-spin" /> Loading…
          </div>
        ) : (
          <>
            {/* Service-provider details to hand to the IdP */}
            {(conn?.sp_metadata_url || conn?.sp_acs_url) && (
              <div className="space-y-3 rounded-md border border-border bg-muted p-4">
                <Overline as="p">
                  Give these to your identity provider
                </Overline>
                {[
                  ["ACS (Reply) URL", conn.sp_acs_url],
                  ["SP metadata URL", conn.sp_metadata_url],
                ].map(([label, val]) => (
                  <div key={label} className="space-y-1">
                    <p className="text-xs text-muted-foreground">{label}</p>
                    <div className="flex items-center gap-2">
                      <code className="flex-1 truncate rounded bg-white px-2 py-1 font-mono text-xs">
                        {val}
                      </code>
                      <CopyButton value={val} />
                    </div>
                  </div>
                ))}
              </div>
            )}

            <form onSubmit={save} className="space-y-4">
              <FormField label="IdP Entity ID" htmlFor="idp-entity">
                <Input
                  id="idp-entity"
                  value={form.idp_entity_id}
                  onChange={(e) =>
                    setForm({ ...form, idp_entity_id: e.target.value })
                  }
                  placeholder="https://idp.example.com/metadata"
                />
              </FormField>
              <FormField label="IdP SSO URL" htmlFor="idp-sso">
                <Input
                  id="idp-sso"
                  value={form.idp_sso_url}
                  onChange={(e) =>
                    setForm({ ...form, idp_sso_url: e.target.value })
                  }
                  placeholder="https://idp.example.com/sso"
                />
              </FormField>
              <FormField label="IdP X.509 certificate (PEM)" htmlFor="idp-cert">
                <Textarea
                  id="idp-cert"
                  value={form.idp_certificate}
                  onChange={(e) =>
                    setForm({ ...form, idp_certificate: e.target.value })
                  }
                  rows={4}
                  placeholder="-----BEGIN CERTIFICATE-----&#10;…&#10;-----END CERTIFICATE-----"
                  className="flex w-full rounded-md border border-input bg-transparent px-3 py-2 font-mono text-xs shadow-sm placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring"
                />
              </FormField>
              <label className="flex items-center gap-2 text-sm text-foreground">
                <input
                  type="checkbox"
                  checked={form.enabled}
                  onChange={(e) =>
                    setForm({ ...form, enabled: e.target.checked })
                  }
                  className="h-4 w-4 rounded border-input accent-primary"
                />
                Enable SSO for this workspace
              </label>
              <div className="flex gap-2">
                <Button type="submit" disabled={saving}>
                  {saving ? <Loader2 className="h-4 w-4 animate-spin" /> : null}
                  Save connection
                </Button>
                {conn?.configured && (
                  <Button
                    type="button"
                    variant="ghost"
                    onClick={() => setConfirmRemove(true)}
                    disabled={saving}
                  >
                    <Trash2 className="h-4 w-4" />
                    Remove
                  </Button>
                )}
              </div>
            </form>
          </>
        )}
      </CardContent>
    </Card>
    <ConfirmDialog
        open={confirmRemove}
        onOpenChange={setConfirmRemove}
        title="Remove the SSO connection?"
        description="Team members signing in through your identity provider will need email/password or social login instead."
        confirmLabel="Remove connection"
        destructive
        busy={saving}
        onConfirm={remove}
      />
    </>
  );
}

export default function Security() {
  const { user } = useAuth();
  const canManageSSO = user?.role === "owner" || user?.role === "admin";

  return (
    <div>
      <PageHeader
        title="Security"
        description="Manage two-factor authentication and your active sessions."
      />
      <div className="max-w-3xl space-y-6">
        <MfaSection />
        <SessionsSection />
        {canManageSSO && <SSOSection />}
      </div>
    </div>
  );
}
