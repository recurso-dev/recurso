-- Supports ListByObject (GET /v1/events?object_id=...) for the dashboard's
-- per-object timeline rail without scanning all events for the tenant.
CREATE INDEX IF NOT EXISTS idx_events_tenant_object_created
    ON events (tenant_id, object_id, created_at DESC);
