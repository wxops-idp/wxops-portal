# Local Development

## Without an identity provider (quickest)

Runs the portal against the bundled example catalog, with OIDC skipped. Add to `backend/.env`
(copied from `backend/.env.example`):

```bash
DEV_BYPASS_AUTH=true                        # local development only
SESSION_SECRET=<openssl rand -hex 32>
CATALOG_LOCAL_DIR=./internal/catalog/examples
```

Then run `make dev-backend` and `make dev-frontend` in separate terminals.

The examples directory (`backend/internal/catalog/examples/`) contains a complete multi-system catalog — payments, identity, platform, observability — with components, APIs, resources, groups, and example RFCs/ADRs under `docs/`.

---

## Manual Setup (three terminals)

Use this to run the full login flow, with hot-reload for frontend and backend.

```bash
# Terminal 1 — Dex (upstream OIDC identity provider)
docker run -p 5556:5556 \
  -v $PWD/deploy/dex-config.yaml:/etc/dex/config.yaml \
  ghcr.io/dexidp/dex:v2.44.0 dex serve /etc/dex/config.yaml

# Terminal 2 — Go backend (reads backend/.env automatically)
cp backend/.env.example backend/.env
# edit backend/.env
make dev-backend

# Terminal 3 — Next.js dev server (hot reload)
make dev-frontend
# http://localhost:3000
```

The Go backend reads `backend/.env` on startup via `godotenv.Load()`. Real environment variables always take precedence over `.env` values.

---

## Static Cluster Config (no hub cluster needed)

When running locally without a Kubernetes hub cluster, use `clusters.json` to register spoke clusters:

```bash
# backend/.env
CLUSTERS_CONFIG_FILE=./clusters.json
```

See `backend/clusters.example.json` for the full field reference including both Pinniped authentication modes (Impersonation Proxy and KubeAPI Aggregation Layer).

---

## Makefile Reference

```
make dev-backend     go run ./cmd/main.go  (from backend/)
make dev-frontend    npm run dev           (from frontend/)
make backend-build   go build -o bin/server
make backend-lint    go vet ./...
make backend-tidy    go mod tidy
make frontend-build  npm run build
make frontend-lint   npm run lint
```
