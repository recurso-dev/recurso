import { useEffect, useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { Save } from "lucide-react";

import { endpoints } from "@/lib/api";
import { toast } from "@/components/ui/sonner";
import { PageHeader } from "@/components/patterns/PageHeader";
import { EntityScopeSelect } from "@/components/patterns/EntityScopeSelect";
import { FormField } from "@/components/patterns/FormField";
import { Skeleton } from "@/components/patterns/LoadingSkeleton";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Card, CardContent } from "@/components/ui/card";
import { ErrorState } from "@/components/patterns/ErrorState";

const EMPTY = {
  enabled: false,
  legal_name: "",
  vat_number: "",
  country_code: "",
  street: "",
  city: "",
  postal_zone: "",
};

// EU e-invoicing settings (Track C): the opt-in flag + the EN 16931 seller
// identity used to generate UBL 2.1 invoices. Enabling requires a complete
// seller identity (the backend rejects an incomplete opt-in).
export default function EUEInvoiceSettings() {
  const queryClient = useQueryClient();
  const [config, setConfig] = useState(EMPTY);
  const [entityId, setEntityId] = useState("");

  // Load the saved config; a missing config (404) just leaves the defaults.
  const { data, isLoading: loading, isError: loadError, refetch } = useQuery({
    queryKey: ["eu-einvoice-config", entityId],
    queryFn: async () => (await endpoints.getEUEInvoiceConfig(entityId)).data?.data || null,
  });
  useEffect(() => {
    setConfig(data ? { ...EMPTY, ...data } : EMPTY);
  }, [data, entityId]);

  const set = (patch) => setConfig((prev) => ({ ...prev, ...patch }));

  const saveMutation = useMutation({
    mutationFn: (cfg) => endpoints.updateEUEInvoiceConfig(cfg, entityId),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["eu-einvoice-config", entityId] });
      toast.success("EU e-invoicing settings saved");
    },
    onError: (err) =>
      toast.error(err?.response?.data?.error?.message || "Failed to save settings"),
  });
  const saving = saveMutation.isPending;

  const handleSave = (e) => {
    e.preventDefault();
    saveMutation.mutate(config);
  };

  return (
    <div className="mx-auto max-w-3xl">
      <PageHeader
        title="EU e-invoicing"
        description="Generate EN 16931 (UBL 2.1) structured invoices. Off by default — enable it only for tenants under an EU e-invoicing mandate."
        actions={<EntityScopeSelect value={entityId} onChange={setEntityId} />}
      />

      {loading ? (
        <Skeleton className="h-96 w-full rounded-xl" />
      ) : loadError ? (
        <ErrorState
          title="Couldn't load EU e-invoicing settings"
          message="We couldn't reach the settings service, so the form is hidden to avoid saving blanks over your saved configuration."
          onRetry={() => refetch()}
        />
      ) : (
        <form onSubmit={handleSave}>
          <Card>
            <CardContent className="space-y-6 pt-6">
              <div className="flex items-center justify-between rounded-lg border border-border p-4">
                <div>
                  <h3 id="eu-einvoice-enable-label" className="text-sm font-medium text-foreground">
                    Enable EU e-invoicing
                  </h3>
                  <p className="text-sm text-muted-foreground">
                    Generate an EN 16931 UBL document on each invoice, delivered via the
                    configured transport.
                  </p>
                </div>
                <Switch
                  aria-labelledby="eu-einvoice-enable-label"
                  checked={config.enabled}
                  onCheckedChange={(next) => set({ enabled: next })}
                />
              </div>

              <p className="text-xs text-muted-foreground">
                Seller party — the details every generated invoice carries. Required to enable.
              </p>

              <FormField label="Legal name" htmlFor="legal_name">
                <Input
                  id="legal_name"
                  value={config.legal_name}
                  onChange={(e) => set({ legal_name: e.target.value })}
                  placeholder="Acme GmbH"
                />
              </FormField>

              <div className="grid grid-cols-1 gap-6 sm:grid-cols-2">
                <FormField label="VAT number" htmlFor="vat_number">
                  <Input
                    id="vat_number"
                    value={config.vat_number}
                    onChange={(e) => set({ vat_number: e.target.value.toUpperCase() })}
                    placeholder="DE123456789"
                    className="font-mono"
                  />
                </FormField>
                <FormField label="Country (ISO code)" htmlFor="country_code">
                  <Input
                    id="country_code"
                    value={config.country_code}
                    onChange={(e) => set({ country_code: e.target.value.toUpperCase().slice(0, 2) })}
                    placeholder="DE"
                    maxLength={2}
                    className="font-mono uppercase"
                  />
                </FormField>
              </div>

              <FormField label="Street" htmlFor="street">
                <Input
                  id="street"
                  value={config.street}
                  onChange={(e) => set({ street: e.target.value })}
                  placeholder="Hauptstr. 1"
                />
              </FormField>

              <div className="grid grid-cols-1 gap-6 sm:grid-cols-2">
                <FormField label="City" htmlFor="city">
                  <Input
                    id="city"
                    value={config.city}
                    onChange={(e) => set({ city: e.target.value })}
                    placeholder="Berlin"
                  />
                </FormField>
                <FormField label="Postal code" htmlFor="postal_zone">
                  <Input
                    id="postal_zone"
                    value={config.postal_zone}
                    onChange={(e) => set({ postal_zone: e.target.value })}
                    placeholder="10115"
                  />
                </FormField>
              </div>

              <div className="flex justify-end">
                <Button type="submit" disabled={saving}>
                  <Save className="h-4 w-4" />
                  {saving ? "Saving…" : "Save settings"}
                </Button>
              </div>
            </CardContent>
          </Card>
        </form>
      )}
    </div>
  );
}
