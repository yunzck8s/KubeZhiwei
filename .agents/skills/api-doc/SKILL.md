---
name: api-doc
description: Generate or update docs/openapi.yaml from controller/router.go and DTO structs. Use when documenting HTTP APIs or updating OpenAPI contracts.
---

# api-doc — generate OpenAPI from Gin routes

`docs/openapi.yaml` is **not** checked into git by default; generate or refresh it on demand from the code source of truth so consumers get an accurate contract.

## Source of truth
1. **Routes & Auth**: `controller/router.go` (`InitApiRouter`), `middle/rbac_routes.go` (`RoutePolicies`), and `middle/token_auth.go` (`IsAPIPath`, `readonlyDeniedGET`). Routes span `/api/k8s/*` (incl. `/api/k8s/crds/*`, `/api/k8s/velero/*`, `/api/k8s/hosts/*`, `/api/k8s/grafana/*`, `/api/k8s/apm/*`, `/api/k8s/coroot/*`, `/api/k8s/monitor/nginx-analytics/*`, `/api/k8s/nginx-gateway/*`), `/api/market/*`, `/api/v1/{traces,profiles}`, `/api/alerts/*`, `/api/agent/*` (incl. `/api/agent/mcp`, `/api/agent/sessions*`, `/api/agent/schedules*`, `/api/agent/memory*`, `/api/agent/files/*`), `/api/middleware/*`, `/api/notifiers`, `/api/audit/*`, `/api/auth/*`, `/api/iam/*`, plus WebSocket upgrades `/ws`, `/ws/ssh`, `/ws/log`, `/ws/logs/tail` and probes `/testapi`, `/healthz`, `/readyz`. Note chained `.GET(...).POST(...)` calls in `router.go`.
2. **Request params**: each handler in `controller/*.go` binds an anonymous or model struct with `form:"..."` (GET/query via `ctx.Bind` / `ShouldBindQuery`) or `json:"..."` (POST/PUT/DELETE body via `ctx.ShouldBindJSON` / `ShouldBind`).
3. **Responses**: standard handlers return `ctx.JSON(status, gin.H{"msg": ..., "data": ...})`. Data shapes come from `service/*.go` / `model/*.go` structs and raw client-go objects (`metadata`/`spec`/`status`). Document the known envelope exceptions from [`CONTEXT.md`](../../../CONTEXT.md) (`/api/k8s/node/list` → `{"nodes":[...]}`; `/api/k8s/version` → `{"data": "<string>"}`; `/api/k8s/ingress` → `{"data": <bool>}`). Note OTLP/pprof ingest routes (`/api/v1/traces`, `/api/v1/profiles`), `/api/agent/files/raw`, and `/api/agent/schedules/runs/:runId/report` return raw payloads/sandboxed HTML rather than the JSON envelope. Also check existing domain API specs under `docs/api-<topic>.md` when updating focused endpoint contracts.

## Procedure
1. Parse `controller/router.go` and `middle/rbac_routes.go` to enumerate `{method, path, handlerRef, policy}` and group by prefix (`k8s-*`, `nginx-gateway`, `market`, `grafana`, `apm`, `v1`, `alerts`, `agent`, `middleware`, `notifiers`, `audit`, `auth`, `iam`).
2. Extract query/path/body parameters and trace response schemas to `service/*.go` / `model/*.go`.
3. Emit OpenAPI 3.1 to `docs/openapi.yaml` with `BearerAuth` security scheme, shared `ApiEnvelope` (`{msg, data}`), and explicit overrides for envelope exceptions and SSE endpoints (`POST /api/agent/chat`, `GET /api/agent/chat/attach`).
4. If `docs/openapi.yaml` already exists locally, diff and update while preserving hand-written descriptions/examples.
5. Validate with `npx @redocly/cli lint docs/openapi.yaml` and report the result.

## Conventions
- Never invent endpoints not registered in `controller/router.go`. If a dynamic payload shape is ambiguous, annotate `description: "TODO: confirm dynamic shape"` rather than guessing.
