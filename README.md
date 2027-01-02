# Hey Cloud Backend

REST API for [Hey Cloud](https://heycloud.id): accounts, orders, iPaymu payments, and automated deployment of landing pages, backends and databases across VPS nodes from any provider.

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
| `DB_PASSWORD` | Any password without a `$` or quotes. |
| `JWT_SECRET` | `openssl rand -base64 48` |
| `ENCRYPTION_MASTER_KEY` | `openssl rand -base64 32` |
| `SUPERADMIN_EMAIL`, `SUPERADMIN_PASSWORD` | Your first admin login, 12 characters or more |

Then start everything, or only MySQL with the API on your machine:

```sh
docker compose --env-file .env -f deploy/docker-compose.yml up --build

docker compose --env-file .env -f deploy/docker-compose.yml up -d mysql
go run ./cmd/server
```

The API listens on `http://localhost:3039`. Startup applies migrations and seeds a superadmin, the default catalogue (**placeholder prices**), three page templates and, in mock mode, two sample nodes. Seeding never overwrites existing data. `server migrate` and `server seed` run those steps alone.

By default nothing outside your machine is touched: nodes and payments are simulated.

## Products

| Product | What the client gets | Runs as |
| --- | --- | --- |
| `landing_page` | A website from Git, a Docker image or a ZIP, or a page from a template with room for photos | nginx container, or one with the client's own code |
| `backend` | Their own app, from a checked ZIP, a public Docker image or a Git repository with a `Dockerfile` | the client's container |
| `database` | Private MySQL, MariaDB, PostgreSQL or Valkey server, on its own or as an add-on to a backend | its own container, on the backend's network or behind a gate |
| `bundle` | One of each, for one price | the packages it names |

Each product has any number of sizes, which are rows in `packages` and managed at `/admin/packages`. A bundle has no limits of its own: it names one package of each product and its parts get those limits.

**Databases** of a backend have no public port, so only that backend reaches them. Those ordered on their own can be reached from the internet, see *Databases without a backend*. The client picks the engine when ordering, at the same price, and cannot change it later:

| `engine` | Image | Variables the backend gets |
| --- | --- | --- |
| `mysql` (default) | `mysql:8.4` | `DB_HOST`, `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD`, `DATABASE_URL` |
| `mariadb` | `mariadb:11.8` | the same, also with a `mysql://` URL |
| `postgresql` | `postgres:18` | the same, with a `postgresql://` URL |
| `valkey` | `valkey/valkey:9`, the open source fork of Redis | `REDIS_HOST`, `REDIS_PORT`, `REDIS_PASSWORD`, `REDIS_URL` |

Passwords and environment variables are encrypted at rest and never returned to admins. The SQL engines have no storage limit of their own, so the API measures every database each 5 minutes and makes a full one read-only (deleting still works) until there is room. Valkey keeps its data in RAM and refuses new data at half the RAM of the package. A database with an unpaid renewal is read-only too, whatever its engine, and is writable again right after the payment. A move to another node takes the database along (see *Moving a service to another node*).

**Storage** of every database package is set at `/admin/packages`. More storage reaches existing databases at once. Less storage only applies to new orders: `client_databases.storage_gb` keeps what an existing database had.

To add an engine, extend the `engine` column, `engines` in `render.go`, `NewDatabaseLogin`, `site-compose.yml.tmpl` and the `case` blocks in `node.sh`. MongoDB is left out on purpose: its licence (SSPL) makes a company that sells it as a service publish the source of its whole platform.

### Files of backends

Every deployment starts a fresh container, but the files that an app saves stay. They have a hard limit, the `storage_gb` of the package (100 MB, 5 GB and 20 GB by default) plus what the client bought on top, see [Storage add-ons](#storage-add-ons). When it is reached the app cannot write more, but can still delete.

**What is kept**

- `/data`, whose path is also in the variable `STORAGE_DIR`, for every app.
- The usual upload folders: `storage/app` in Laravel, `uploads` in PHP and Node.js, `media` in Django and so on. The lists are in `internal/service/files.go`; add a folder there when a tech stack needs one. Other folders of this kind are kept when the image has them.
- Every `VOLUME` of the image.
- Up to 10 folders that the client adds in the app settings. Files, folders with code and system folders are refused.

Files that a new version ships in a kept folder are added, but a file that is already there always wins. Removing a folder from the list hides its files and does not delete them. Frontends that only nginx serves keep nothing.

A new Laravel project without a database add-on uses SQLite, and its database is kept in `/data`, like the key it generates when `APP_KEY` is not set. The same goes for `db.sqlite3` of Django.

**How it works.** Each backend has a file system of its own in a sparse file, `/opt/heycloud/files/<id>.img`, mounted next to it. It grows while the app runs, within minutes after a payment or a change of the package, and the image never shrinks. A lower limit is kept by a file of root, `hc+reserved`, that takes the rest of the space; files above the limit stay, and what the client deletes is not given back. `heycloud-files.service` mounts all of them before Docker starts. A move to another node takes the files along (see *Moving a service to another node*). Use is measured with every deployment and each 5 minutes.

Sparse files only take the space that is used, so the packages on a node can add up to more than its disk. Watch the disk at `/admin/monitoring`.

### Databases without a backend

A `deployments` row with `template_type = 'database'` and its `client_databases` row, on one invoice. It therefore renews, moves, is backed up and is suspended like any other service.

- **Address.** `<subdomain>.heysite.cloud` and a port from 20000 to 29999 that is unique across all nodes, so both stay the same after a move. **Open TCP 20000 to 29999 in the firewall of every server provider**, or clients cannot connect.
- **Gate.** The database container itself has no public port. `hc-gate-<id>`, an nginx proxy, is the only way in and checks the address of each visitor (`gate.conf.tmpl`). Clients edit the list with `PUT /deployments/{id}/database/access`; it is applied in the background and repeated every minute until the node has it. A new list also ends open connections. IPv4 only.
- **Encryption** is required. MySQL, MariaDB and PostgreSQL refuse plain connections themselves; for Valkey the gate speaks TLS. Each database has a certificate from a CA of its own, valid for 30 years, whose key is thrown away. Clients download the CA to verify the server.
- **Administrators** of the engines cannot log in from outside, except the one of Valkey with its own random password.
- A backend on the same node is seen with an internal address, so it only gets in while the list is open. Order the add-on for that instead.

## How an order goes live

1. `POST /api/v1/orders` creates a `pending_payment` deployment per part and one invoice due in 24 hours, less any voucher.
2. `POST /api/v1/invoices/{id}/pay` returns the iPaymu payment page.
3. iPaymu calls `POST /api/v1/webhooks/ipaymu`. The API reads the transaction back from iPaymu, marks the invoice `paid` and queues the deployments.
4. A worker picks a node, deploys, checks its certificate and marks it `active`.

**Without iPaymu.** While `IPAYMU_VA` or `IPAYMU_API_KEY` is empty, the API runs with online payments switched off. Clients can still order. The payment button then leads to a page that asks them to contact you, and nothing is installed until staff marks the invoice as paid at `/admin/orders`, within the 24 hours that an order is open. `GET /api/v1/payment-options` tells the website. Online payments start with the first restart that has both values, also for invoices that are still open.

In development with empty iPaymu credentials, `POST /api/v1/dev/invoices/{id}/simulate-payment` replaces step 3.

**Routing.** The least loaded `active` node that carries the package's `target_node_tag` wins. There is no fallback to other tags. If no node fits, the deployment becomes `failed` with the reason in its log, and a superadmin can choose a node and retry.

**Unpaid orders** are closed 6 hours after the due date, which frees the hostname.

## Renewals

Every 5 minutes the API moves each service along. `internal/domain/renewal.go` holds the rules:

| When | What happens |
| --- | --- |
| 10 days before the term ends, monthly or yearly | the renewal invoice is created and emailed |
| 5 days and 1 day before | reminder |
| at the end of the term | reminder, the service keeps running for 3 more days |
| 3 days after | the service is suspended; its data stays |
| 30 days after | the invoice expires; the client can ask for a new one from the service page |

- **Price.** A renewal costs what the order cost before its voucher, or what its bigger package costs after an upgrade. `order_items` holds these prices. Changing a package's price only affects new orders and upgrades.
- **Term.** Paying before the suspension continues the old term, so no days are lost or given away. Paying after it starts a term at that moment.
- **Coming back.** Payment lifts the suspension by itself, but never one by an admin (`suspended_unpaid` tells them apart). An admin who confirms a bank transfer marks the invoice as paid.
- **One invoice per order.** A bundle, or a backend ordered with its database, is renewed as a whole. A database added later has its own term and invoice. If only that one is unpaid, the backend keeps running and the database becomes read-only.
- **Always a warning first.** Nothing is suspended unless a renewal invoice was due at least 3 days earlier, and an invoice is due no sooner than 3 days after it was created. This also covers services from before renewals existed.
- **Cancelling** a renewal invoice does not make the service free: it is suspended when the grace period ends.

## Upgrades

Clients move a service to a bigger package of the same product on the service page (`GET` and `POST /api/v1/deployments/{id}/upgrade`, and `.../database/upgrade`). The rules are in `internal/domain/upgrade.go` and `internal/service/upgrades.go`:

- **What counts as bigger.** An active package that costs more than the client pays now, with no limit lower and at least one higher. Smaller packages are not offered, because the data may not fit.
- **Price.** The difference per term, for the days that are left, and at least Rp10,000 (`domain.MinPaymentIDR`). The end of the term and the billing cycle stay. Vouchers do not apply. The new package has today's price, and the next renewals cost that too.
- **Paying.** The invoice is open for 24 hours, and nothing changes until it is paid. Choosing another size replaces it. Then the service is deployed again, which interrupts it briefly. A service that is suspended or busy at that moment gets its new size afterwards (`deployments.resized_from`).
- **Renewal first.** From the moment a renewal is due to be invoiced, or while one is open, the renewal has to be paid before an upgrade. A new renewal closes an open upgrade. So the two invoices never carry prices that contradict each other.
- **Parts of an order.** A backend and its database are upgraded separately, also when they were ordered together. A bundle is upgraded as a whole.
- **Servers.** The service stays on its node when the node has enough CPU, memory and disk for it. If not, or if the bigger package has another node tag, it moves to another node with its database and files, and is stopped while they are copied. Staff can move it live beforehand. A size that no node can take cannot be ordered. How many services share a node is still up to `max_deployments`, so watch the load in monitoring.
- **Late money.** A payment for an upgrade that no longer fits, because it was replaced or the term changed, is logged for staff and has to be refunded.

## Storage add-ons

The storage in a package is the `storage_gb` that a superadmin sets at `/admin/packages`. It may be a fraction: 0.1 is 100 MB, the least that can be sold (`domain.StorageMB`). Raising it applies to every existing service at once. Lowering it only applies to new orders, because `deployments.storage_gb` remembers what the client was sold.

Clients buy more for a landing page or a backend without a bigger package (`GET` and `POST /api/v1/deployments/{id}/storage`). The sizes and prices are rows in `addons`, managed on the same admin page. The rules are in `internal/service/storage.go`:

- **Price.** Like an upgrade: the price for the days that are left, at least Rp10,000, on an invoice with `upgrade_of`. After that it is part of every renewal of the order. Vouchers do not apply. Later price changes do not touch what was sold.
- **Adding up.** A client can buy as often as they like. `order_items` holds the total as one row of the order (`landing_page_storage` or `backend_storage`), and `deployments.extra_storage_gb` the size.
- **No deployment.** The limit changes on the node while the service runs.
- **Stopping.** `PUT .../storage/renewal` with `renew: false` marks the item with `ends`. It is left out of the next renewal, and a renewal invoice that is already open is replaced by a cheaper one. The storage goes when the term that was paid with it is over (`deployments.extra_storage_ends_at`), also when the renewal is paid earlier. Files above the limit are never deleted, but the app cannot write until there is room.
- **Databases** have no add-on. They get more storage with a bigger package.

A new kind of add-on needs a value in `addons.kind`, a product in `order_items`, `OrderItem.IsAddon`, and its effect in `settleUpgrade` and `endAddons`.

## Invoices and payment history

Clients see their payments, newest first, through `GET /api/v1/invoices?status=paid&sort=paid_at` and download any invoice from `GET /api/v1/invoices/{id}/pdf`. `internal/invoicepdf` draws the PDF on request, so nothing is stored.

Set your business details in `INVOICE_SELLER_NAME`, `_ADDRESS`, `_NPWP`, `_EMAIL` and `_PHONE`. Empty values are left out. They apply to every download, also of older invoices.

Clients add their own company, address and NPWP or NIK in their account settings, see [Account settings](#account-settings).

The PDF is a commercial invoice, not a tax invoice (*faktur pajak*), and shows no PPN. A payment confirmed by an admin does not show the admin's note.

## Emails

Clients get an email when an order waits for payment, when a payment arrives, when a new service can be opened for the first time, 3 days before an unused voucher for new clients ends, when staff answers a ticket, and to choose a new password. Buyers of a domain also hear when it is registered or cannot be, and when it is due for renewal. Any service that offers SMTP works.

1. Add `heycloud.id` as a sending domain at the mail service, and create the DNS records it asks for (SPF, DKIM, DMARC) in Cloudflare. Without them emails land in spam.
2. Put the service's values in the API's environment as `SMTP_HOST`, `SMTP_PORT` (587 or 465), `SMTP_USERNAME` and `SMTP_PASSWORD`, set `MAIL_FROM` to a sender on that domain, and restart the API.
3. Check them. This sends one email and prints the mail server's answer:

   ```sh
   docker run --rm --env-file .env heycloud-api test-email you@example.com
   ```

Some server providers block outgoing SMTP ports. If the check times out, try port 465, or ask the provider to open the port.

How it works:

- **Outbox.** `Mail.Queue` (`internal/service/mail.go`) stores an email in the `emails` table, in the transaction of the change it reports, and a background task sends it within seconds. Content is encrypted, and removed once the email is sent or given up.
- **Failures** are tried again after 1, 4, 9... minutes, at most an hour apart, for three days or until the email is pointless. `last_error` in the table has the reason, and the API logs it. An address that the server refuses is not tried again.
- **Once per event.** An email with a `Key` that was used before is dropped. If the API stops in the middle of sending, that one email can arrive twice.
- **Adding one.** Write a `mail.Message` in `internal/service/notices.go`. All emails share one layout, `internal/mail/message.html`.

**Password reset.** The link works once, for an hour, and one account gets at most one every 5 minutes. A new password ends all open sessions. Admins and superadmins can use it too, and still need their second step. Without SMTP the website hides it.

## Languages

The website is in Indonesian and English. `users.language` is `id` or `en` and decides the language of emails and PDF invoices. It comes from the page someone registers on, and the website keeps it up to date through `PUT /api/v1/auth/me/language`.

- **Emails and PDFs.** Every text has both languages side by side: `l.Pick("Tagihan", "Invoice")`, where `l` is a `format.Language`. It also writes dates and amounts. Set `mail.Message.Language`, the fixed parts of the layout follow it. Emails to staff about outages and mining are only in Indonesian.
- **Packages.** `name_en`, `description_en` and `features.items_en` are optional and fall back to the Indonesian text. Invoices keep the name of that moment in `description` and `description_en`.
- **The rest.** Error codes, log messages and template texts are translated by the frontend. A log message that clients see needs its English text in `src/lib/i18n/en-api.ts` there, or English pages show it in Indonesian.
- **Client websites** are not translated: their content belongs to the client.

## Updates without downtime

`POST /api/v1/deployments/{id}/update` brings a client's application to its newest version while the old one keeps serving. `GET` on the same path first tells whether there is one: the node compares the running image digest with the registry, or the running commit with the chosen branch, which is the default one unless the client picked another through GitHub. An application from a ZIP is updated with a new upload, which passes the same checks.

`node.sh update` builds or pulls the new version, starts it as a second container, and waits until it opens its port. It must survive the first seconds, and must not answer `/` with a 5xx error unless the old version does too. Only then Caddy moves over, and the old container gets time to finish its requests. If anything fails before that, the new container is removed and the old one was never touched.

- The deployment stays `active`; `update_state` holds the progress, so an update survives a restart of the API.
- Changed settings of a running application go the same way. "Pasang ulang" (`/redeploy`) still stops and reinstalls.
- Both versions run for about a minute, with the same database. The node needs memory for both, and a migration that the new version runs must not break the old one.
- Kept folders are mounted in both versions for that minute. A new version that needs a folder that cannot be kept is refused.
- WebSocket connections are cut at the switch and have to reconnect.

`TEST_DOCKER=1 go test ./internal/orchestrator -run TestUpdateKeepsServing` loads a page all through good and bad updates, and fails on any lost request. It needs port 80.

## ZIP uploads

A client sends a project as a ZIP to `POST /api/v1/uploads`, gets the list of problems or an upload ID, and uses the ID as the source of a backend or a landing page. Nothing is stored, built or run before the checks pass (`internal/projectzip`).

**What is checked**

- Limits: 50 MB as a ZIP, 250 MB unpacked, 25 MB per file, 10,000 files. Sizes are counted while reading, so ZIP bombs stop early.
- Paths that leave the project folder, links, device files, encrypted and duplicate entries are refused.
- Programs (Windows, Linux, macOS, Android, Java) and archives inside the ZIP are refused, by content and by name.
- Known patterns of crypto miners, web shells and reverse shells are refused.
- [ClamAV](https://www.clamav.net) scans every file. When it does not answer, nothing is accepted.

The approved files are repacked, and only that copy is deployed. Its SHA-256 is compared before every deployment. `node_modules`, `vendor` (next to a `composer.json`), `.git`, build caches and system files are left out, because the build creates what it needs.

**What it cannot do.** No check can prove that a program is harmless. The rest depends on isolation: every build, from Git too, runs in a BuildKit of its own with memory, CPU, process and time limits, and every site has its own container and network, few Linux capabilities, and memory, CPU and process limits. Containers still share the kernel of the node, so keep nodes updated and put nothing else on them. Disk use outside the kept folders and outgoing traffic of a container are not limited, and cloud metadata addresses are not blocked, so do not put secrets in a server's user data.

**Tech stacks.** A `Dockerfile` in the main folder is used as it is. Without one, `detect.go` recognizes the project and `recipes.go` writes the Dockerfile:

| Files | Runs as |
| --- | --- |
| React, Vue, Svelte, Angular, Astro, Gatsby, other projects with a `build` script | built once, served by nginx |
| Next.js, Nuxt, SvelteKit (`adapter-node`), NestJS, Express and other Node.js servers | Node.js, with npm, pnpm, yarn or bun |
| Laravel, Symfony, CodeIgniter, plain PHP | Apache with PHP 8.3, or 8.5 when Composer asks for a newer one. Migrations run at every start, and the MySQL, MariaDB or PostgreSQL add-on is connected by itself in Laravel, CodeIgniter 4 and Symfony |
| Django, FastAPI, Flask, other Python with a `main.py` or `Procfile` | gunicorn or uvicorn. Django migrations run at every start |
| Go, Java (Maven, Gradle), ASP.NET Core | compiled, then run without the build tools |
| `index.html` | nginx |

The client's environment variables are available while building, so `VITE_*` and `NEXT_PUBLIC_*` work. Anything else, such as Ruby or Rust, needs a Dockerfile.

**Landing pages** take the same three sources, and no files are kept for them. Their packages have little memory, so a project without a Dockerfile must end up as static files: `needs_server` on the upload is true for the others, such as Next.js without `output: "export"`, and the API then points to a backend. A Git repository needs no Dockerfile here: the node clones it, and `prepareSource` in `ssh.go` runs the same detection on its main folder. A template is the fourth way.

**Settings.** `CLAMAV_ADDR` is required outside development; without it uploads are switched off. ClamAV needs about 2 GB of memory and no public port. `UPLOAD_DIR` keeps the approved projects and, in `photos`, the photos of landing pages. Later deployments and migrations need both, so include it in backups. Uploads that no service uses are deleted after a day. A reverse proxy in front of the API must allow request bodies of 50 MB.

## GitHub

Clients connect their GitHub account, choose a repository (private too) and a branch, and from then on every push updates the service. It works for landing pages and backends, and uses a GitHub App, which is free.

**Register Hey Cloud once.** The API must already run on a public https address, because GitHub reports pushes to it:

1. Set `API_URL=https://api.heycloud.id` and restart the API.
2. Sign in to github.com with the account that should own the app. To let an organisation own it, be an owner there.
3. Sign in to Hey Cloud as superadmin, open `/admin/github` and press the button. Enter the organisation first if there is one.
4. Confirm the name on GitHub's page. GitHub sends you back, and clients can connect right away.

There are no keys to copy: GitHub hands them to the API, which stores them encrypted. The app asks for read access to code and metadata, and nothing else. On your own machine the page explains that an https address is missing; a tunnel to the API and its address in `API_URL` solve that.

**A push** arrives at `/api/v1/webhooks/github` with a signature. The commit is written to the service and the update runs as described in *Updates without downtime*, so a bad push leaves the old version in place, and the client gets an email. Pushes during an update are joined into one more update for the newest commit. A failed push is not tried again; the next one is. `auto_deploy` turns this off per service.

**Who may read what.** Everything a client chooses is checked against their own read permission on GitHub, when they choose it and before every deployment, so somebody who leaves a team can no longer deploy its code. The installation number that GitHub puts in the browser's address is never trusted. A node gets a key for that one repository, valid for one hour, in a file that only root reads and that is deleted after the clone.

Deleting the registration at `/admin/github` disconnects every client. Running services are not touched. Delete the app on GitHub too.

## Google sign-in

Clients can use "Lanjutkan dengan Google" next to email and password. The button appears once the credentials below are set.

1. In the [Google Cloud console](https://console.cloud.google.com/auth/clients), configure the consent screen (audience: External) and create an OAuth client of type **Web application**.
2. Add the authorized redirect URIs `https://api.heycloud.id/api/v1/auth/google/callback` and, for local work, `http://localhost:3039/api/v1/auth/google/callback`. No JavaScript origins are needed.
3. Put the values in the API's environment as `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET`, and set `GOOGLE_REDIRECT_URL` to the URI of that environment. Restart the API.
4. Set the app's publishing status to **In production**. While it is in testing, only the test users you list can sign in.

How accounts are matched:

- An account is tied to the permanent Google ID, not to the email address.
- A new email creates a client without a password, after asking for the WhatsApp number that sites and payments need.
- An email that already has an account needs that account's password once. Registration does not verify emails, so linking without it would let someone who registered another person's address keep access.
- Superadmins and admins are always refused and use their password.

## Account settings

Clients manage their own account below `/api/v1/account` (`internal/service/accounts.go`). Staff accounts are refused there.

- **Photo.** Every upload is decoded, cropped and written again as a 256 pixel JPEG (`internal/avatar`), so no metadata and no foreign bytes are kept. Photos live in the database. Their address is random and changes with every new photo.
- **WhatsApp number.** Landing pages show it, so a new number publishes the client's active pages again. A suspended page keeps the old one until its next deployment.
- **Email.** The new address has to confirm through a link that works once, for an hour. The old address is told. This needs SMTP.
- **Sessions.** Changing the email or password, or "sign out other devices", ends all other sessions. The last two keep the browser in use signed in. `users.session_version` is part of every session.
- **Password.** Changing the email or password, connecting or disconnecting Google and deleting the account ask for the password. A client who only uses Google chooses one first, through the reset email.
- **Billing details.** Company, address and NPWP or NIK appear on invoices. An unpaid invoice follows the account. Payment fixes the details in `invoices.buyer`, and they never change after that.
- **Export.** A JSON file with the account, services, invoices and tickets.
- **Deletion.** Refused while the client has a service that is not cancelled, or an unpaid invoice. It erases the photo, contact details, billing details, tickets, logs, uploads and site content. Orders and invoices stay, paid ones with their buyer, because tax law asks for 10 years. The user row stays as "Akun dihapus".

A service cannot be ended by the client or in the console yet, so a client who ever had one that was paid for cannot delete the account alone.

## Admins

The superadmin creates admins at `/admin/admins` and picks the console features each one may use. An admin has full use of an assigned feature and no access to the others, in the console and in the API. Only superadmins manage admins.

- `internal/domain/features.go` lists the features.
- `internal/handler/router.go` ties each `/admin` route to one. A route registered on `r` is for superadmins only, so new routes start closed.
- `TestConsoleRoutesAreGuarded` calls every console route as each kind of admin.

Changes apply to an admin's next request. Deactivating an admin or setting a new password ends their open sessions.

To add a feature: add its constant to `domain.Features`, register its routes with `feature(domain.FeatureX)`, and add it to `Feature` in the OpenAPI file and to `src/lib/features.ts` in the frontend.

## Two-step login

Superadmins and admins need a code from an authenticator app after their password, at every login. They cannot switch it off, and their first login connects the app. Clients can turn it on and off on their account page, and then need the code after Google sign-in too. Connecting an app shows ten recovery codes, each of which works once.

**Recovery**, from the first that applies:

1. Phone lost: sign in with a recovery code and connect the new phone on the page *Keamanan akun*.
2. Recovery codes lost too, as a client: staff with the feature *Pelanggan* checks who is asking and presses **Ponsel dan kodenya hilang** on the customer's page. This emails a link to the account's own address that turns two-step login off, works once and for 24 hours. Staff never sees the link, and signing in still takes the password or Google. It needs a mail service.
3. Recovery codes lost too, as an admin: a superadmin presses **Atur ulang** at `/admin/admins`.
4. Recovery codes lost too, as a superadmin, or as a client without a working mail service: run this on the API server. It removes the second step, and staff connects a new phone at the next login.

   ```sh
   docker exec heycloud-api /server reset-two-step you@heycloud.id
   ```

   So whoever can sign in to that server can always get back in. If the password is lost as well, reset it by email.

How it works:

- A correct password only gives a cookie for the second step (`internal/service/two_step.go`). `Auth.Authenticate` refuses every session of an account with a second step that did not pass it, whichever way it was opened, and every staff session without one. A password reset opens no session, so it does not get around the code.
- Five wrong codes in a row pause the account for 15 minutes, and the owner gets an email. A code never works twice.
- Turning it on takes the password, if the account has one. Another phone, new recovery codes and turning it off take a code. Turning it on or off and connecting a phone end all other sessions.
- `TwoStep.Confirm` asks for a code before other sensitive changes.
- Keys and recovery codes are encrypted with `ENCRYPTION_MASTER_KEY`. If that key is lost, use step 4.
- Codes depend on the time, so keep the clock of the server synchronized (the default on Ubuntu and Debian).

## Vouchers

Superadmins manage discount codes at `/admin/vouchers`. A voucher takes off a percentage (optionally capped) or a fixed amount, and can be limited by minimum order, product, billing cycle, period, total uses and uses per client.

- The discount applies to one invoice. The invoice keeps its subtotal, discount and code, so later changes to the voucher do not alter it.
- With a product limit, only the matching packages of an order are discounted. The minimum order looks at the whole order.
- Uses are counted from invoices. An unpaid order holds its use, and gives it back when it expires or is cancelled.
- At least Rp10,000 (`domain.MinPaymentIDR`) stays to be paid, because payment channels refuse tiny amounts. A voucher that covers the whole order skips payment and deploys at once, so give such codes a usage limit.
- **New clients.** With `new_user_days`, only clients who signed up at most that many days ago can use a voucher. It pays for one package of the order, the dearest that fits, and for no add-ons. A second account with the same phone number, or with the email address on a paid invoice of a deleted account, counts as the same client. They must have confirmed their email address: with the link from the dashboard (24 hours), by signing in with Google, by resetting the password, or by changing the address. So without SMTP settings only Google users can claim. `smallest_only` limits a voucher to the cheapest size on sale of each product.
- **First month free.** Migration 33 adds `GRATIS1BULAN`: one Landing Page, Backend or Database of the smallest size, monthly, within 14 days of signing up, for the first 100 orders. Raise, change or stop it in the console. `GET /api/v1/vouchers/welcome` tells a client whether they can still claim one, and `GET /api/v1/vouchers/offer` tells visitors whether new clients are offered one, for the badge on the price list. The service renews at its normal price, and is suspended like any other when the renewal is not paid.

## Business figures

`GET /api/v1/admin/analytics` feeds the console's home page. Nothing is stored for it: every number is counted from users, invoices and services.

- Revenue is what clients paid after vouchers, on the day the payment arrived. Days and months are WIB.
- The current period ends now, so the previous one stops at the same time of its last day or month.
- An invoice has no lines, so revenue is split by what the order contained. A backend ordered with a database is a kind of its own.
- `monthly_value_idr` is the list price of everything that runs. It is not income: a client may not renew. Renewals and upgrades count as revenue of the product they belong to, but not as placed orders.

## Support tickets

Clients open tickets at `/dashboard/support`, optionally about one of their services, and staff answers at `/admin/support`.

- `open` waits for staff, `answered` waits for the client. A message on a closed ticket opens it again.
- The staff list starts with whoever has waited longest. Further messages from a client keep their place.
- Clients see answers as coming from the team, without the name of the person who wrote them.
- A client can have 10 tickets that are not closed (`domain.MaxActiveTickets`).

## Page templates

Templates live in the `site_templates` table, and a superadmin manages them at `/admin/templates` in the console. No release is needed. The ones in `internal/sitepage/builtin` are added on startup, each of them once: `seeded_templates` remembers which an installation has received, so new ones arrive with a release and deleted ones stay away. To add one, put its `.html` and `.json` there and its name at the end of the list in `Builtin()`. When a release changes a built-in page, startup also replaces the stored one if nobody has edited its HTML: add the SHA-256 of the old page to `retired` in `internal/sitepage/sitepage.go`, and keep every old field, because clients have content in them. The photos of the samples are in the website's repository, in `public/templates/photos`.

In the dashboard, clients edit each list one row at a time, such as their products. A list whose columns include `price` and `label` gets a sold-out switch, which writes `Habis` in `label`; the page decides how to show that. `POST /deployments/{id}/content/preview` renders content that was not published yet.

A template is one HTML page in Go [`html/template`](https://pkg.go.dev/html/template) syntax plus the fields clients fill in. `{{.site_name}}` and `{{.whatsapp}}` are always available; every other value needs a field. Lists are looped over, and the page's own values are reached with `$` inside:

```html
{{range .products}}
  <h3>{{.name}}</h3>
  <a href="https://wa.me/{{$.whatsapp}}?text={{.name}}">Pesan</a>
{{end}}
```

Fields of type `image` take an uploaded photo or an https link. `POST /api/v1/deployments/{id}/photos` decodes every upload and writes it again (`internal/photo`), at most 2000 pixels wide, so pages load fast and no metadata or foreign bytes are kept. Photos count towards the storage of the landing page. A deployment copies those that the page shows to the node, where the page finds them at `/photos/<name>`. Photos that no page shows are deleted after a day. An unpaid order can hold 20 MB.

Every field may be empty, so wrap optional parts in `{{if .address}}...{{end}}`. Client values are escaped. The template's own HTML and scripts are not, so only add HTML you trust. Edits reach existing sites the next time each one is deployed.

## Backups

Every night from 02:00 WIB each running client database is dumped and the files of each backend are packed, encrypted and stored outside the nodes. Applications keep running meanwhile. Staff restores them at `/admin/backups`. Clients restore files on their service page, and need the **backup add-on** to see, download and restore the backups of a database.

Set it up once:

1. Create a **private** bucket at any provider with an S3-compatible API, such as Cloudflare R2, Backblaze B2, Wasabi, AWS S3 or IDCloudHost. Use another provider than the one of your nodes.
2. Create an access key that may read, write, list and delete in that bucket only.
3. Set `BACKUP_S3_ENDPOINT` (such as `https://<account>.r2.cloudflarestorage.com`, without the bucket), `BACKUP_S3_BUCKET`, `BACKUP_S3_ACCESS_KEY_ID`, `BACKUP_S3_SECRET_ACCESS_KEY` and, if your provider names one, `BACKUP_S3_REGION` in the API's environment. Restart the API.
4. Press **Tes penyimpanan** at `/admin/backups`. It writes, reads and deletes a small file.

How it works:

- **Keys stay on the API server.** Dumps stream from the node through the API to the storage, encrypted with a key made from `ENCRYPTION_MASTER_KEY`. Nodes never see storage credentials, and the provider cannot read the data.
- **Retention.** Backups of a database are deleted after the days of its add-on. Without the add-on that is `BACKUP_RETENTION_DAYS` (1), and only staff can use them, to bring back a lost server. Those of files are deleted after `BACKUP_FILES_RETENTION_DAYS` (7). The newest regular one of each always stays. A suspended database is stopped, so it keeps its last backup and gets no new ones.
- **Files that did not change** are not stored again. The last backup of them is marked as still current instead, and stays.
- **Failures** are repeated every half hour, up to six attempts a night. `/admin/backups` lists databases and files without a backup from the last 26 hours first.
- **A restore** first reads the whole backup to check it, then saves the current data as a backup of its own, and only then replaces it. If one of the first two steps fails, nothing changes. An interrupted import is repeated.
- **A lost server.** Restore onto another node at `/admin/backups` and tick the option that skips saving the current data. The backend is installed there with the data of the backup, and its other data (files or database) from the latest backup of that.

**The add-on.** The superadmin sets days and prices as add-ons of the kind `database_backup`; it starts with 7 days for Rp5,000 a month. Clients add it to an order, or later on the service page, where it runs with the term of the database and is part of its renewal. iPaymu takes no payment under Rp10,000, so a client can pay more than the rest of the term costs. That part is kept in `invoices.credit_idr` of the order and comes off the next renewal. A client who stops the add-on has it until the end of the paid term. Downloads of MySQL and MariaDB leave out the account that made a view, trigger or procedure, so they can be imported on any server.

A database file that an app writes itself, such as SQLite, is copied while it is in use, so its backup can be damaged. Offer the database add-on for data that matters.

Only the databases and kept files of clients are covered. Page content and accounts live in the API's own MySQL, which you must back up yourself, together with `ENCRYPTION_MASTER_KEY`, for example with a nightly cron job that copies to the same storage:

```sh
mysqldump --single-transaction --routines --triggers heycloud | gzip > heycloud-$(date +%F).sql.gz
```

If everything but the bucket and the master key is lost, `server backup-key` prints the passphrase with which [`age`](https://github.com/FiloSottile/age) opens any backup: `age -d <file> | gunzip`. The folder names carry the deployment ID and subdomain.

`node.sh` holds what is specific to a database engine in `db_dump` and `db_load`. A dump must be gzipped; nothing else looks inside it.

## Real nodes

Set `ORCHESTRATOR_MODE=live`. A server needs:

- Ubuntu, Debian, Fedora, AlmaLinux or Rocky Linux, freshly installed is best
- ports 80 and 443 free and reachable, and TCP 20000 to 29999 for databases without a backend
- real virtualization (KVM, VMware or a physical server), because the files of backends need loop devices. Most OpenVZ and LXC servers do not have them and are refused
- SSH as `root`, or as a user with passwordless `sudo`, with TCP forwarding allowed (the default)

Add the node through `POST /api/v1/admin/nodes`. The API then sets it up over SSH in the background: Docker, Caddy (which obtains HTTPS certificates by itself), node-exporter, cAdvisor and Prometheus. `GET /nodes/{id}/logs` shows the progress. A node receives sites once `is_prepared` is true. `POST /nodes/{id}/setup` repeats the setup, which repairs a node or updates it to the versions in `deploy/templates`; running sites keep working. Every site gets its own container, network, and memory and CPU limits.

The default catalogue needs nodes tagged `umkm-shared` (landing pages) and `high-cpu` (backends). One node can have both tags. `max_deployments` counts services, not memory: a backend with a database can use 1 GB or more, so set it with the sizes you sell in mind.

The server's SSH host key is pinned on first contact, and a changed key is refused. After a reinstall, update the node with `reset_host_key: true`.

## Moving a service to another node

Staff moves a running or suspended service in the console, or with `PUT /api/v1/admin/deployments/{id}/node`. Its status does not change meanwhile. `deployment_moves` keeps one row per move, and the admin view of a deployment shows the latest one as `move`.

1. **Copying.** The service keeps running. The new node gets the same image, settings, certificates and files, and a first dump of the database. Loading that dump is the rehearsal: it shows that it works and how long the switch will take. Too little disk space, another CPU architecture, a blocked port or a missing certificate end the move here.
2. **Switching.** The old node sends visitors to the new one, which holds their requests. The service stops, the changes since the first copy follow, and both nodes compare the number of rows in every table and the list of files. Then the service starts on the new node and the database of the API is updated.
3. **Opening.** The held requests are answered by the new node. They took a few seconds longer than usual, and none was refused.
4. **Relaying.** The old node forwards visitors who still have its address and keeps its copy for a day, or for as long as a custom domain has its address in an A record. That client gets an email. Then the old copy is removed. Until then the service uses a place on both nodes.

| What moves | What visitors notice |
| --- | --- |
| A website without kept files | Nothing |
| A backend, or a website with files or a database | One request that takes a few seconds longer, more for a big database |
| A database without a backend | Open connections close, and the address answers again after a few seconds |

- **Failures.** Before the API saves the new node, every failure brings the service back on the old one, which still has everything. After that the move only goes forward, because the new node has newer data. Both are repeated until they work, also after a restart of the API.
- **Long switches.** Visitors can be held for five minutes at most. If the rehearsal took over two minutes, the move ends with `long_pause`. `allow_long_pause` moves it anyway, and then visitors see a short notice that reloads by itself. Choose a quiet hour.
- **Cancelling** works until the switch starts: `POST .../move/cancel`. `POST .../move/finish` removes the old copy at once, and visitors with the old address then find nothing.
- **Open connections**, such as WebSockets and long downloads, end when the service stops, and programs reconnect. An application also loses what it keeps only in memory or outside its kept folders, as in any new deployment.
- **Firewalls.** The old node must reach ports 80, 443 and 20000 to 29999 of the new one.
- **Monitoring and visits** start empty on the new node. Run the setup of older nodes again, so that forwarded visitors are counted by their own address.
- **Order.** Moves run one after another, and the data passes through the server of the API. Updates, deployments and restarts of the same service wait or are refused until the switch is over.

A service that is queued or failed is not running, so it is installed again on the chosen node instead, and takes its data along from the old one if that still has it.

### Emptying a whole server

`POST /api/v1/admin/nodes/{id}/evacuation`, or *Pindahkan semua* on the node page, moves every service off a node, to one chosen node or spread over the least loaded nodes with the tag of each package. The services move live and one after another, as above. The node is set to *Maintenance* first, so that it gets no new services; this also pauses its outage alerts.

- `GET .../evacuation` lists what still needs the node. When the list is empty, nothing of a client is left there, and the node can be deleted and the server switched off. That is a day after the last move, or right after `POST .../evacuation/finish`.
- Services that fit nowhere, that failed to move or that are being installed stay. Run it again once there is room or the cause is gone. A failed service has to be repaired, or assigned to another node by hand.
- It needs a server that still answers. After a crash, restore the services from their backups.
- It moves what clients have. The API, its database and this website are not part of it.

## Monitoring

Each node measures itself, and the superadmin console at `/admin/monitoring` draws the charts.

| Source on the node | Measures |
| --- | --- |
| node-exporter | CPU, memory, disk and network of the server |
| cAdvisor | CPU and memory of every container |
| Caddy | requests, status codes, response times and traffic per hostname |
| Prometheus | collects the above every 15 seconds and keeps 15 days, at most 2 GB |
| `visits.py` | visitors and page views per website and day |

They listen on `127.0.0.1` only (ports 19090, 19100, 19101 and 19180). The API queries Prometheus through its SSH connection, so no port has to be opened. It reads the latest state of every node each 30 seconds and keeps that in memory; history is read when a chart is opened. On an almost empty node they used about 80 MB of memory together. Prometheus is limited to 512 MB, cAdvisor to 256 MB and node-exporter to 64 MB.

Visits to `http://` addresses are counted once, after the redirect. A site that moves to another node starts with an empty history there.

### What clients see

Clients see the monitoring of their own services at `/dashboard/services/{id}/monitoring`. CPU and memory are percentages of the package, never megabytes or cores, and errors do not mention the server. The API keeps each reading for 30 seconds, because every reading is an SSH login.

**Visitors.** Caddy logs page requests to `/opt/heycloud/caddy/visits`. The container `heycloud-visits` counts them every 10 seconds and empties the log, which can never be larger than about 100 MB. The API fetches the counts every 2 minutes and stores them in `site_visits`, so they survive moves and are not limited to 15 days.

- A page view is a `GET` from a browser that is answered with an HTML page. Images, API calls, errors, link previews, bots and prefetches do not count.
- A visitor is a different IP address and browser on one day in Jakarta. Somebody who comes back the next day counts again.
- IP addresses are on disk for seconds and never leave the server. What is kept is a hash with a random salt that is replaced every day.
- A backend that only answers with JSON has requests, but no visitors.

Nodes that were set up before this existed need **Siapkan ulang** once, and their sites count from their next deployment.

## Outage alerts

Every minute the API checks each server and each live website from outside, and emails staff when one stops answering and again when it is back. `/admin/monitoring` lists current and past outages, and has a button that sends a test email.

- **Server:** down when neither its SSH port nor port 443 accepts a connection. Its websites are then not reported one by one.
- **Website or app:** down when `https://` on the node fails, has no valid certificate, or answers with a 5xx status. Every other answer counts as up, also 404.
- **Three checks in a row** must agree, so an alert comes 2 to 3 minutes after the start, and a restart alerts nobody. Everything that one round finds goes into one email.
- **Not checked:** servers in maintenance or offline with their websites, and services that are suspended, being deployed, or without a certificate yet. Set a server to maintenance before planned work.
- When a server fails while the API has no internet access itself (1.1.1.1 and 8.8.8.8 do not answer either), the round is skipped.
- Checks are `HEAD` requests, which the traffic figures leave out. An application that answers `HEAD` with an error is asked again with `GET`.

`ALERT_EMAILS` names the recipients. While it is empty, every superadmin gets the emails. Without a mail service the outages are only listed in the console. With `ORCHESTRATOR_MODE=mock` everything counts as up.

The API cannot report its own outage. Let an external uptime service watch `/healthz` as well.

## Mining guard

Every 5 minutes the API checks each node for services that mine cryptocurrency, and emails staff (`ALERT_EMAILS`, or all superadmins) about new ones. **It never suspends by itself**, because honest work can look the same. Staff decides at `/admin/mining`: suspend, or mark as safe, which ignores the same signals for 30 days.

| Signal | Means |
| --- | --- |
| a process, command or environment variable names a miner or pool | certain |
| the running program contains mining code, also when it was renamed | certain |
| connections to a known pool | certain |
| connections to a port that pools use | suspected |
| 85% or more of its CPU for 6 hours, with 10 seconds of CPU or more per request | suspected |

- **Blocking.** An nftables table of its own (`heycloud_guard`) refuses connections from client containers to known pools and to ports such as 3333 and 14444. An honest service that needs one of those ports cannot reach it. The lists are in `internal/service/mining.go` and `deploy/templates/guard.sh`. Pools behind Cloudflare are not blocked, because other websites share those addresses.
- **Before a deployment** known miners are refused by image or repository name, pool addresses in environment variables, and words in the code from Git (ZIP uploads have their own checks).
- **After a suspension for mining** a payment does not bring the service back. Only staff does. The client gets an email with the reason.
- **On the node** `deploy/templates/guard.sh` runs as root. Existing nodes need nothing: the first check installs nftables. The console shows nodes where the check fails.
- **Limits.** A miner that is packed or unknown, reaches an unknown pool over port 443 and stays under 85% of its CPU is not noticed. The rules return before Docker starts when a server restarts, on servers with systemd, and otherwise at most 5 minutes later. The CPU limit of the package is what bounds the damage in every case.

With simulated nodes, a service whose address starts with `miner` or `busy` is reported, to try the console.

## What containers can reach

The rules of `guard.sh` also cover everything else that clients run: applications, builds, and the containers that read their Git repositories.

| From a client container to | |
| --- | --- |
| the internet, and websites on the same node | open |
| private networks and the metadata service of the provider (`169.254.169.254`) | refused, except DNS |
| the node itself | only the ports that visitors can reach too, never SSH |
| port 25 | refused, because spam would get the address of the node blocked. Applications send mail over 587 or 465 |

- The first scan loads the rules, at most 5 minutes after a node was added.
- A Docker image must come from a registry with a public domain name, because Docker itself fetches it, outside these rules.
- A Git repository may hold 1 GB and take 10 minutes. Its download has 1 GB of memory and one CPU core.
- `TEST_DOCKER=1 go test ./internal/orchestrator -run TestGuardFirewall` checks the rules with real containers, as root.

## Automatic DNS

Free client sites live on `SITES_DOMAIN`, `heysite.cloud`. The website, API and email stay on `heycloud.id`, so a phishing page of a client cannot get those on a blocklist. The website has the same name in `src/lib/deployment.ts`; change both together.

Choose it before the first client site goes live. A later change does not move existing sites: they need a new deployment, clients must change their CNAME, and the records in the old zone must be removed by hand.

With `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ZONE_ID` set, the API manages one record per free subdomain:

- **First deployment:** the record is created just before the site is deployed.
- **A move, or a changed node address:** the record follows the site. It changes once the new node serves it.
- **Every 5 minutes:** missing or wrong records of live sites are repaired, which also covers sites from before this was set up. Records of released names are removed.

Create the token at *User settings > API credentials > API tokens* with the *Edit Zone DNS* template, limited to the zone of `SITES_DOMAIN`, which is `heysite.cloud` and not `heycloud.id`. `CLOUDFLARE_ZONE_ID` is the ID of that same zone. Do not use the Global API Key.

Managed records carry a comment such as `heycloud:production:42`. Records without it are never changed or removed, and their names cannot be ordered. The exception is a record made by hand for a client site that already has the right address, which is adopted. Staging and production can share a zone, but give them different `SITES_DOMAIN` values.

Records are *DNS only*, because Caddy on the node obtains the certificate. Check the [record quota](https://developers.cloudflare.com/dns/manage-dns-records/) of your Cloudflare plan: it caps the number of client sites with a free subdomain.

## Custom domains

A client can add, replace or remove one custom domain per site, while ordering or later, at `/api/v1/deployments/{id}/domain`. Every site has a free subdomain, and the custom domain is a CNAME to it:

```
www.tokobudi.com  CNAME  tokobudi.heysite.cloud  A  <node>
```

The API keeps the last record right (see *Automatic DNS*), so a site can move to another node without the client doing anything (a bare domain with an A record is the exception, see below). An order with only a custom domain gets a subdomain made from it.

- **Checks.** The API looks the domain up every minute at first, then less often, up to every hour. `POST .../domain/check` does it at once. With the mock orchestrator every domain connects at once.
- **Only connected domains are served.** Caddy asks for a certificate when it first sees a hostname and waits longer after every failure, so it must not see one before DNS is right.
- **Bare domains** such as `tokobudi.com` cannot have a CNAME by the DNS standard. Clients can use `www`, a provider that flattens CNAMEs (Cloudflare does), or an A record. An A record does not follow a move to another node: the old node then forwards visitors until the client has changed it, and the client gets an email.
- **Ownership.** A domain can be on one site only. A CNAME to a site's own subdomain proves control and takes the domain over from any other site. An A record proves less, because sites on a node share its address. So a name below a domain that another client has connected always needs the CNAME.
- **Cloudflare proxy.** Clients who use Cloudflare must set the record to *DNS only*. The subdomain records must stay *DNS only* too, because Cloudflare refuses a proxied target that belongs to another account.

`www.tokobudi.com` and `tokobudi.com` are two names. To have both, the client forwards one to the other at their domain provider.

## Selling domains

Clients choose between the free address, a domain that they have, and a new domain. A new one can be ordered with a landing page or backend (`new_domain` in `POST /api/v1/orders`) or later for a service (`POST /api/v1/deployments/{id}/domain/purchase`). The rules are in `internal/service/domain_sales.go`:

To start selling:

1. Become a reseller at [RNA.id](https://rna.id/signup/) and add a deposit. Every registration and renewal is paid from it at once, so keep it filled.
2. Create an API key in their dashboard, and allow the IP address of the API server there.
3. Set `RNA_RESELLER_ID` and `RNA_API_KEY` in the API's environment. `docker run --rm --env-file .env heycloud-api test-registrar` prints the deposit when the key works.
4. Leave the default nameservers of the account at RNA.id's own (`ns1.rdash.id`, `ns2.rdash.id`), because the API sets the records there.
5. Set your prices at `/admin/domains`, above the reseller prices including VAT, and restart the API.

Without a key, domains are simulated in development and not sold elsewhere.

- **Price.** Per year and per extension, set at `/admin/domains`. The prices in migration 35 are placeholders. Vouchers do not cover domains, so an order with a free month still has the domain to pay.
- **Owner.** The client enters the owner. At RNA.id that is a customer per email address, with a contact for every other set of details. Names that the registry sells at a premium price count as taken.
- **Registration** starts when the invoice is paid, because it cannot be undone. Until then the name is only held here, and someone else can register it elsewhere. The API looks in the registrar's account before it registers or renews, so an attempt whose answer got lost is not paid twice.
- **Records.** The A records of `@`, `www` and other names in use point at the server of the service, and follow it to another one. Both the bare name and `www` are served.
- **DNS management.** Clients manage all other records (A, AAAA, CNAME, MX, TXT) at `/dashboard/domains/{id}`, with one click for Google Workspace email. Records live only at RNA.id. Every change reads the zone and sends it back as a whole, which their API documents as replacing all records. NS and SOA records are left out, and RNA.id sets them.
- **Nameservers.** Clients can switch a domain to their own nameservers, such as Cloudflare's, and back. Meanwhile the API leaves the records at RNA.id alone, and the domain works like one from elsewhere: the dashboard shows the records that the website needs. Migration 36 remembers which nameservers the registrar had set, for the way back.
- **Trouble.** A failed attempt is repeated after 1, 2, 4... minutes, at most an hour. Superadmins get an email after the third one, for example when the deposit is empty. When someone else took the name, the client and the superadmins get an email, and staff refunds by hand.
- **Renewal.** The invoice comes 30 days before the end, with emails then, 7 days and 1 day before, and at the end. Clients pay by hand. An unpaid name is given up 30 days after its end. Until then staff can renew it at the registrar, and the new date is taken over.

## Going to production

1. Have a MySQL 8 database and an empty server for the API. Do not run client sites on the same server: their Caddy needs ports 80 and 443.
2. Add `heysite.cloud` to Cloudflare and wait until the zone is active. Create its API token (see *Automatic DNS*).
3. Copy `.env.example` to `.env` on the server and set at least `APP_ENV=production`, `ORCHESTRATOR_MODE=live`, `TRUST_PROXY_HEADERS=true`, `WEB_URL=https://heycloud.id`, `API_URL=https://api.heycloud.id`, `CORS_ALLOWED_ORIGINS=https://heycloud.id,https://www.heycloud.id`, `SITES_DOMAIN=heysite.cloud` with the Cloudflare token and zone ID, the database (`DB_*`), the two secrets, the first superadmin, `IPAYMU_ENV=production` with the iPaymu credentials, the mail service, the backup storage, `UPLOAD_DIR=/data/uploads` and `CLAMAV_ADDR=clamav:3310`. `deploy/docker-compose.yml` is for local use.
4. Build and start the API. It migrates and seeds the database by itself:

   ```sh
   docker build -f deploy/Dockerfile -t heycloud-api .
   docker network create heycloud
   docker run -d --name clamav --restart unless-stopped --network heycloud -v clamav-data:/var/lib/clamav clamav/clamav:stable
   docker run -d --name heycloud-api --restart unless-stopped --network heycloud --env-file .env \
     -v heycloud-uploads:/data/uploads -p 127.0.0.1:3039:3039 heycloud-api
   curl http://127.0.0.1:3039/healthz
   ```

   The `heycloud-uploads` volume holds the projects that clients sent as a ZIP. Without it they are lost when the container is replaced. A `DB_HOST` of `127.0.0.1` would mean the container itself, so use an address that it can reach. ClamAV needs a few minutes for its first start.

   Docker reads `--env-file` literally, so write values without quotes there, also those with spaces.
5. Put a reverse proxy with HTTPS in front as `api.heycloud.id`. With Caddy: `api.heycloud.id { reverse_proxy 127.0.0.1:3039 }`.
6. Deploy the website (see its README) with `NEXT_PUBLIC_API_URL=https://api.heycloud.id`.
7. Sign in at `/admin`, connect an authenticator app, save the recovery codes, set the real prices at `/admin/packages`, and add the first nodes with the tags `umkm-shared` and `high-cpu`. Register Hey Cloud on GitHub at `/admin/github` (see *GitHub*).

To update, back up the database and the uploads volume, build again and replace the container. Deploy the API and the website together. `golang-migrate` skips a migration whose number is lower than one already applied, so a new migration always takes the next free number (000006 is unused on purpose).

### Deploying from GitHub

`.github/workflows/ci.yml` does steps 3 and 4 on every push to `main` whose tests pass: it builds the image, pushes it to Docker Hub as `heycloud-api:latest` and replaces the container on the VPS. Until the secrets exist, it skips this with a warning.

Add them under *Settings > Environments > main > Environment secrets*, and limit that environment to the branch `main`. Nothing else is read from a `.env` on the server. `.env.example` explains each setting; write values without quotes.

- **Docker Hub and VPS:** `DOCKER_USERNAME`, `DOCKER_TOKEN` (with write access), `SERVER`, `SERVER_USERNAME`, `SERVER_PASSWORD`, `SERVER_PORT` (22 when empty). The user must be allowed to run Docker.
- **Required:** `DB_HOST`, `DB_NAME`, `DB_USER`, `DB_PASSWORD`, `JWT_SECRET`, `ENCRYPTION_MASTER_KEY`, `SUPERADMIN_EMAIL`, `SUPERADMIN_PASSWORD` (12 to 72 characters).
- **Needed for online payments:** `IPAYMU_VA`, `IPAYMU_API_KEY`. Without them you confirm payments by hand.
- **Needed for emails, client addresses and ZIP uploads:** `SMTP_HOST`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `MAIL_FROM`, `CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_ZONE_ID`, `CLAMAV_ADDR`.
- **Optional:** `DB_PORT` (3306 when empty), `PORT` (3039 when empty; the proxy on the server must point to the same one), `SMTP_PORT`, `MAIL_REPLY_TO`, `GOOGLE_*`, `RNA_*`, `BACKUP_S3_*`, `ACME_EMAIL`, `ALERT_EMAILS`, `INVOICE_SELLER_*`. To try the iPaymu sandbox first, set `APP_ENV` to `staging` and `IPAYMU_ENV` to `sandbox`.

The addresses, such as `https://api.heycloud.id`, are in the workflow itself. A new setting of the API must be added there too, or it never reaches the server.

On the server you still do once: install Docker and curl, set up MySQL and the HTTPS proxy of step 5, and start ClamAV as in step 4 (create the network first) if you set `CLAMAV_ADDR` to `clamav:3310`. For a MySQL on the same server, set `DB_HOST` to `host.docker.internal` (the workflow also turns `localhost` and `127.0.0.1` into that) and let it accept connections from Docker's networks, not from the internet.

Each deployment stops the API for a few seconds, because only one may use the database. If the new version does not answer within two minutes, the previous one is started again and the run fails; the run names the usual causes, and `docker logs heycloud-api-failed` on the server tells the rest. The previous version cannot start when the new one already changed the database, so fix such a problem with a new push. Back up the database before a release with a new migration.

Keep in mind:

- Use `APP_ENV=production`. It refuses mock payments, the iPaymu sandbox and the mock orchestrator, and marks the session cookie `Secure`. Try the sandbox with `APP_ENV=staging`.
- Set `TRUST_PROXY_HEADERS=true` behind your own reverse proxy, otherwise rate limits treat all visitors as one.
- Back up `ENCRYPTION_MASTER_KEY` away from this server. Without it every node credential must be entered again, and no backup can be opened.
- Run one API process per database. Startup recovery assumes no other process is deploying.
- Never give the session cookie a `Domain`. Every other host of `heycloud.id` would receive it.

### Known limits

- **The RNA.id client has never talked to a real account.** It follows their published API and was tested against a stand-in. Buy one cheap domain yourself before you announce domain sales. Check there that a second TXT record, a DKIM key over 255 characters and an MX record arrive as entered, and whether the records survive a change of nameservers and back.
- **Renewals have no recurring charge.** iPaymu payments are one-off, so clients pay each renewal by hand.
- **Suspended services are never deleted.** They keep their data and their place on the node until someone removes them.
- **New tickets do not notify staff.** Clients get answers by email, staff sees new messages in the console only. Messages are text without attachments.
- **A database can pass its limit** between two checks. The files of backends cannot.
- **Builds run on the node that serves clients**, with at most half of its CPU and memory each.
- **The disk space of a container outside its kept folders is not limited**, and neither is the size of an image.
- **Client sites share one domain.** A phishing page on `*.heysite.cloud` can get the free addresses of all clients on a blocklist, and client sites can set cookies for each other. Listing the domain in the Public Suffix List limits both.
- **Signing out only removes the cookie.** *Sign out other devices* ends sessions on the server.
- **Private repositories work with GitHub only** (see *GitHub*). Other Git servers and Docker images must be public. Private code from elsewhere can be uploaded as a ZIP.
- **Private submodules and Git LFS files are not fetched**, because the key for a deployment opens one repository.
- **Packages can only get bigger**, and keep their billing cycle.
- **Database passwords cannot be changed** by clients, and databases are not reachable over IPv6.
- **Backups cover the databases and files of clients only**, not the API's own MySQL (see *Backups*).
- **Live moves were tested between two Docker containers that act as servers**, not yet between two real VPS. Move a service of your own first.
- **No activity log** of what each admin changed.
- **No alerts about load.** A full disk or busy server is shown in the console, but only outages send emails.
- **Outage checks skip DNS.** They ask the node directly, so a wrong DNS record goes unnoticed.
- **Disk use per site** is only measured for databases and kept files.

## Tests

```sh
go build ./... && go test ./...
```

The full-flow tests need MySQL and are skipped without `TEST_DB_DSN`. They create and drop their own databases, so the account needs that right:

```sh
docker run -d --name hc-test-mysql -e MYSQL_ROOT_PASSWORD=test -p 127.0.0.1:3307:3306 mysql:8.4
TEST_DB_DSN='root:test@tcp(127.0.0.1:3307)/' go test ./...

# Also test against a real ClamAV:
docker run -d --name hc-test-clamav -p 127.0.0.1:3310:3310 clamav/clamav:stable
TEST_CLAMAV_ADDR=127.0.0.1:3310 go test ./internal/projectzip
```

With Docker, `TEST_DOCKER=1 go test ./internal/orchestrator` also runs every database engine for real: login, dump and restore, storage limit and restart, and the outside access of databases without a backend. It uses ports 29990 to 29993. As root it also tests the kept files: new versions, limits, moves and backups.

`sh internal/orchestrator/testdata/movenodes/run.sh` moves services between two servers, which are containers, while visitors read pages and place orders. It fails when a request fails or an order is missing. Run it after changes to moves, `node.sh` or the Caddy templates.

GitHub Actions (`.github/workflows/ci.yml`) builds, vets and runs all of this on every push to `main`, except the ClamAV, `TEST_DOCKER` and two-server tests. Pull requests are not checked, so run the tests before you merge, and those three by hand after changes to uploads or `deploy/templates`. A push to `main` that passes is also deployed, see [Deploying from GitHub](#deploying-from-github).

## Layout

```
cmd/server              entrypoint
internal/app            wiring, full-flow tests
internal/config         environment
internal/domain         entities, errors
internal/repository     MySQL queries
internal/service        auth, orders, billing, routing, node setup, monitoring, outage alerts, mining guard, deployment workers
internal/handler        HTTP handlers and middleware
internal/photo          photos of landing pages: checks, smaller copies
internal/sitepage       page templates: checks, rendering, built-ins
internal/projectzip     checks of uploaded ZIPs, tech stack detection, Dockerfiles
internal/github         client of the GitHub API, webhook signatures
internal/orchestrator   SSHExecutor, MockExecutor
internal/backup         encrypted backups, S3 storage
internal/invoicepdf     PDF invoices
internal/mail           email layout, SMTP
internal/format         amounts and dates in Indonesian
internal/payment        iPaymu v2, mock gateway
internal/dns            Cloudflare records of client subdomains
internal/registrar      registrar interface, RNA.id, mock
internal/crypto         AES-256-GCM
migrations              versioned SQL
deploy                  Docker files; templates/ is rendered onto nodes
```
