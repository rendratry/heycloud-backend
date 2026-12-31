# Hey Cloud Backend

REST API for [Hey Cloud](https://heycloud.id): accounts, hosting orders, iPaymu payments, and automated website deployment across VPS nodes from any provider.

Go, Chi, `sqlx` and MySQL 8. The frontend lives in [`rendratry/heycloud`](https://github.com/rendratry/heycloud).

**API contract: [`docs/openapi.yaml`](docs/openapi.yaml)**

## Run it locally

Needs Go 1.26+ and Docker.

```sh
cp .env.example .env
```

Fill in the empty values in `.env`:

| Variable | Value |
| --- | --- |
| `MYSQL_PASSWORD` | Any password without shell or URL symbols. Repeat it inside `DB_DSN`. |
| `JWT_SECRET` | `openssl rand -base64 48` |
| `ENCRYPTION_MASTER_KEY` | `openssl rand -base64 32` |
| `SUPERADMIN_EMAIL`, `SUPERADMIN_PASSWORD` | Your first admin login, 12 characters or more |

Then start everything, or only MySQL with the API on your machine:

```sh
docker compose --env-file .env -f deploy/docker-compose.yml up --build

docker compose --env-file .env -f deploy/docker-compose.yml up -d mysql
go run ./cmd/server
```

The API listens on `http://localhost:8080`. Startup applies migrations and seeds a superadmin, three packages, three page templates and, in mock mode, two sample nodes. Seeding never overwrites existing data. `server migrate` and `server seed` run those steps alone.

By default nothing outside your machine is touched: nodes and payments are simulated.

## How an order becomes a website

1. `POST /api/v1/orders` creates a `pending_payment` deployment and an invoice due in 24 hours.
2. `POST /api/v1/invoices/{id}/pay` returns the iPaymu payment page.
3. iPaymu calls `POST /api/v1/webhooks/ipaymu`. The API reads the transaction back from iPaymu, marks the invoice `paid` and queues the deployment.
4. A worker picks a node, deploys the site, checks its certificate and marks it `active`.

In development with empty iPaymu credentials, `POST /api/v1/dev/invoices/{id}/simulate-payment` replaces step 3.

**Routing.** The least loaded `active` node that carries the package's `target_node_tag` wins. There is no fallback to other tags. If no node fits, the deployment becomes `failed` with the reason in its log, and a superadmin can choose a node and retry.

**Unpaid orders** are closed 6 hours after the due date, which frees the hostname.

## Page templates

Templates live in the `site_templates` table, and a superadmin manages them at `/admin/templates` in the console. No release is needed. `internal/sitepage/builtin` only seeds an empty table.

A template is one HTML page in Go [`html/template`](https://pkg.go.dev/html/template) syntax plus the fields clients fill in. `{{.site_name}}` and `{{.whatsapp}}` are always available; every other value needs a field. Lists are looped over, and the page's own values are reached with `$` inside:

```html
{{range .products}}
  <h3>{{.name}}</h3>
  <a href="https://wa.me/{{$.whatsapp}}?text={{.name}}">Pesan</a>
{{end}}
```

Every field may be empty, so wrap optional parts in `{{if .address}}...{{end}}`. Client values are escaped. The template's own HTML and scripts are not, so only add HTML you trust. Edits reach existing sites the next time each one is deployed.

## Real nodes

Set `ORCHESTRATOR_MODE=live`. Each node needs:

- Docker with the compose plugin, plus `flock` (part of `util-linux`)
- ports 80 and 443 free and reachable
- an SSH user that can run Docker and write to `/opt/heycloud`, normally `root`

Add the node through `POST /api/v1/admin/nodes`, then call its `/test` endpoint. The first deployment installs Caddy, which obtains HTTPS certificates by itself. Every site gets its own container, network, and memory and CPU limits.

The server's SSH host key is pinned on first contact, and a changed key is refused. After a reinstall, update the node with `reset_host_key: true`.

## Going to production

- Use `APP_ENV=production`. It refuses mock payments and the mock orchestrator, and marks the session cookie `Secure`.
- Set `TRUST_PROXY_HEADERS=true` behind your own reverse proxy, otherwise rate limits treat all visitors as one.
- Back up `ENCRYPTION_MASTER_KEY`. Without it every node credential must be entered again.
- Run one API process per database. Startup recovery assumes no other process is deploying.
- Never give the session cookie a `Domain`. Client sites live on `*.heycloud.id` and would receive it.

### Known limits

- **Domains and DNS are simulated.** `MockRegistrar` returns made-up availability and creates no records. Until a real registrar is connected, `*.heycloud.id` records must be created by hand; each deployment log says which.
- **No renewals.** `expires_at` is stored, but nothing bills or suspends a site when it passes.
- **Storage is not enforced.** `storage_gb` is shown to clients, not limited on the node.
- **No image uploads.** Photos in page templates are links to images hosted elsewhere.
- **No backups** are taken.

## Tests

```sh
go build ./... && go test ./...
```

The full-flow tests need MySQL and are skipped without `TEST_DB_DSN`. They create and drop their own databases, so the account needs that right:

```sh
docker run -d --name hc-test-mysql -e MYSQL_ROOT_PASSWORD=test -p 127.0.0.1:3307:3306 mysql:8.4
TEST_DB_DSN='root:test@tcp(127.0.0.1:3307)/' go test ./...
```

## Layout

```
cmd/server              entrypoint
internal/app            wiring, full-flow tests
internal/config         environment
internal/domain         entities, errors
internal/repository     MySQL queries
internal/service        auth, orders, billing, routing, deployment workers
internal/handler        HTTP handlers and middleware
internal/sitepage       page templates: checks, rendering, built-ins
internal/orchestrator   SSHExecutor, MockExecutor
internal/payment        iPaymu v2, mock gateway
internal/registrar      registrar interface, mock
internal/crypto         AES-256-GCM
migrations              versioned SQL
deploy                  Docker files; templates/ is rendered onto nodes
```
