# Migrating from Neon to Supabase Postgres

Runbook for pointing Recurso at a managed [Supabase](https://supabase.com) Postgres database.

## Key Recurso-Specific Requirements

### 1. Use **Session Pooler** (port `5432`), NOT Transaction Pooler (`6543`)
Recurso uses:
- `github.com/lib/pq` (extended-protocol prepared statements)
- `tx.PrepareContext` (`internal/adapter/db/mfa_repository.go`)
- `golang-migrate/v4` (advisory locks)

Transaction Pooler (`:6543`) breaks prepared statements and migration locks. The default **Direct** host (`db.<ref>.supabase.co:5432`) is IPv6-only on standard Supabase projects unless the IPv4 add-on is enabled.

Use the **Session Pooler** connection string from **Project Settings → Database / Connect**:
```text
postgres://postgres.<project-ref>:<password>@aws-0-<region>.pooler.supabase.com:5432/postgres?sslmode=require
```

### 2. Size the Go connection pool for Supabase
`internal/adapter/db/postgres.go` defaults to `25` open / `5` idle connections. On Supabase Free/Micro tiers (Session Pooler caps concurrent clients around `15`), set lower bounds per API replica:
```text
DB_MAX_OPEN_CONNS=8
DB_MAX_IDLE_CONNS=2
```
For 2 replicas, keep `replicas * DB_MAX_OPEN_CONNS` comfortably below your plan's pooler client limit.

### 3. Disable Supabase's Data API (PostgREST)
Recurso enforces auth and tenant isolation inside the Go API rather than Supabase RLS. In **Project Settings → Data API**, disable the Data API (or remove `public` from exposed schemas) so `public.*` tables are not reachable via PostgREST.

### 4. Region latency
Keep your Supabase project close to the API host (for example, Cloud Run `asia-south1` pairs best with Mumbai `ap-south-1`). A cross-region project (such as `eu-west-1` ↔ `asia-south1`) works for dev/testing but adds ~100–130ms per DB round-trip.

---

## Path A: Fresh Schema (no Neon data needed)

1. Set `DATABASE_URL` to the Supabase **Session Pooler (`:5432`)** URL with `?sslmode=require`.
2. Set `DB_MAX_OPEN_CONNS=8` and `DB_MAX_IDLE_CONNS=2` (adjust to your tier/replica count).
3. Boot the API (or run `go run ./cmd/seed` only if you want demo data — never in prod).
   `db.RunMigrations(dbURL)` runs all embedded migrations automatically on startup, including `000077_genai_readonly.up.sql`.
4. Verify in Supabase SQL Editor:
   ```sql
   SELECT version, dirty FROM public.schema_migrations;
   SELECT rolname FROM pg_roles WHERE rolname = 'genai_readonly';
   ```
   Ensure `dirty` is `false` and `genai_readonly` exists.

---

## Path B: Preserve Existing Neon Data (`pg_dump` / `pg_restore`)

> `scripts/backup.sh` passes `--no-owner --no-privileges`, so restoring a dump will **not** recreate the `genai_readonly` role or its `GRANT`s. Re-apply step 3 below before using Ask AI.

1. Export from Neon using Neon's **direct (non-pooler)** connection string:
   ```bash
   DATABASE_URL="<neon-direct-url>" ./scripts/backup.sh ./backups
   ```
2. Restore into Supabase using the **Session Pooler (`:5432`)** URL:
   ```bash
   TARGET_DATABASE_URL="<supabase-session-pooler-url>" CONFIRM=yes \
     ./scripts/restore.sh ./backups/recurso-<ts>.dump
   ```
3. Re-create the `genai_readonly` role and grants in Supabase SQL Editor:
   ```sql
   DO $$
   BEGIN
       IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'genai_readonly') THEN
           CREATE ROLE genai_readonly NOLOGIN;
       END IF;
   EXCEPTION WHEN duplicate_object THEN
       NULL;
   END $$;

   GRANT USAGE ON SCHEMA genai TO genai_readonly;
   GRANT SELECT ON ALL TABLES IN SCHEMA genai TO genai_readonly;
   ALTER DEFAULT PRIVILEGES IN SCHEMA genai GRANT SELECT ON TABLES TO genai_readonly;

   DO $$
   BEGIN
       EXECUTE format('GRANT genai_readonly TO %I', CURRENT_USER);
   END $$;
   ```
   *(If `000140_genai_mrr_snapshots` / `000141_mrr_snapshots_entity` views already exist, `GRANT SELECT ON ALL TABLES IN SCHEMA genai` covers them.)*

---

## Cutover & Verification Checklist

1. Confirm `REQUIRE_REDIS=true` and `REDIS_URL` are set in multi-replica deployments (e.g. `k8s/configmap.yaml`).
2. Update `DATABASE_URL`, `DB_MAX_OPEN_CONNS`, and `DB_MAX_IDLE_CONNS` in your deployment secret/config (Cloud Run / Render / K8s) and redeploy.
3. Verify:
   - `GET /health` returns HTTP `200` with `"postgres": {"status": "up"}`.
   - `GET /v1/finance/reconciliation` reports zero discrepancies (when migrating existing data).
   - **Ask AI** executes a read query cleanly (confirms `SET LOCAL ROLE genai_readonly` works).
   - CORS works end-to-end from `https://app.recurso.dev`.
4. Keep the Neon project and `.dump` archive as a read-only rollback until you've verified production traffic.
