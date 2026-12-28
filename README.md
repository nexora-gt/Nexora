# NEXORA

**Together, Independently.** — THE OPEN FORGE.
Independent instances. Connected developers. Open collaboration.

Nexora is a lightweight, decentralized, federated Git forge. Every person or organization can run an independent instance, while repositories, issues, and pull requests are exchanged between instances using the open **Nexora Protocol (NP/1)**.

- **Decentralized** — no central server is required.
- **Federated** — instances interoperate through signed HTTPS messages.
- **Independent** — federation never grants administrative control over a local instance or repository.
- **Open** — the protocol is specified independently of the implementation.
- **Lightweight** — one Go binary, PostgreSQL, and the system Git CLI.

## Scope and Current Limitations

Nexora is not a drop-in replacement for GitHub, GitLab, Forgejo, or Gitea. It is designed to own repositories and federate with other instances, and it can be used alongside existing services.

- **Database**: PostgreSQL 18+ only. There is no SQLite backend.
- **Federation**: NP/1 only. ActivityPub and ForgeFed are design references; no bridge or wire compatibility is provided.
- **CI/CD**: No built-in CI runners, GitHub Actions-compatible workflows, or package/container registry. External CI integrates through repository webhooks (HMAC-SHA256 signed) and the Commit Status API, including branch-protection required checks.
- **Import**: No dedicated GitHub/Gitea importer. Git history, branches, tags, and LFS objects can be migrated with `git` (`clone --mirror` / push). Issues, PRs, wiki, and releases require separate migration through the REST API.
- **Availability**: Self-hosted. The official instance is under development and is not always online.

Public documentation for positioning, migration, CI integration, sizing, threat model, and NP/1 verification lives at <https://nexora-gt.github.io/docs/>.

## Project Status

- **Phase 0** — complete: repository scaffold, plan, NP/1 specification, JSON Schemas, conformance vectors, Go/React build, database migrations, health check.
- **Phase 1** — single-instance core forge implemented: Argon2id accounts, sessions, personal access tokens, repositories and ACLs, Git Smart HTTP clone/fetch/push, branches/trees/blobs/commits/diffs, issues, comments, labels, assignees, pull requests (direct branch and local fork), reviews, merge commits, hidden PR refs, React UI.
- **Phase 2** — public federation implemented: discovery resolution, Ed25519 request and actor signature verification, replay protection, DB outbox/inbox worker with retries/dead-letter, public issue/comment federation, cross-instance public PR create/review/merge/close/update and issue deletion (including source deletion survival via pinned refs), SSRF-safe fetching, instance blocks, and two-instance integration tests.
- **Phase 3** — private federation implemented: remote actor read/write grants, private event audience and TTL cache, grant revocation with purge acknowledgement, private-source PR create/update via short-lived scoped Git bundle capabilities, actor/instance/master key rotation (including online keyring-based rotation), admin cleanup/block APIs, operations/backup guide, and private-federation integration tests. See [`docs/OPERATIONS.md`](docs/OPERATIONS.md).
- **Relay federation** — instances can connect outbound to a lightweight Nexora relay and exchange signed NP/1 requests through an HTTP tunnel, with direct HTTPS fallback. The relay is an untrusted transport: end-to-end instance/actor signatures and local authorization remain authoritative. Both Nexora and the relay run behind Cloudflare Tunnel with trusted-proxy client-IP resolution, cache bypass, and timeout limits. See [`docs/OPERATIONS.md`](docs/OPERATIONS.md#cloudflare-tunnel) and [`docs/OPERATIONS.md`](docs/OPERATIONS.md#9-relay-federation).
- **Batch 2026-12 additions (3)** — Issue template edit and milestone edit/delete UI, wiki revision diff, snippet comment editing, issue comment and PR review list endpoints, viewer-aware user profile repositories, `actor.create`/`actor.delete` events, `issue.create` labels/assignees/milestone payload support, merge queue display, and load-more pagination for issues, pull requests, and notifications. See [`docs/OPERATIONS.md`](docs/OPERATIONS.md).
- **Batch 2026-12 additions (2)** — Issue/PR list filters (label, assignee, author, milestone, text), wiki revision history and search, snippet comments/revisions/fork, instance settings admin API/UI (`instanceName`, `registrationEnabled`), email notification preference enforcement, and improved commit signature inspection. See [`docs/OPERATIONS.md`](docs/OPERATIONS.md).
- **Batch 2026-12 additions** — PR reopen, PR title/body/draft editing, PR labels/assignees/milestone, review dismissal, PR comment federation (`pull_request.comment`), issue comment edit/delete, issue template edit, milestone edit/delete, repository rename/transfer, compare view, zip/tar.gz archive download, commit signature inspection, organization edit/delete, viewer-aware organization repository listing, notification preferences, account self-deletion, instance allowlist, Prometheus `/metrics`, OpenAPI document at `/api/v1/openapi.json`, `sitemap.xml`/`robots.txt`, actor/release federation events, remote PR merge, and LFS lock management API/UI. See [`docs/OPERATIONS.md`](docs/OPERATIONS.md).
- **Additional features** — PR merge strategies (merge commit, squash, rebase) and draft PRs; Explore repository search; issue templates and milestones; federated resolve/activity console; instance admin console (users, blocks, deliveries, audit, stats, key rotation, retry); SSH Git access with per-user SSH keys; code search, blame, and file history; repository follow/subscription delivery (local watch + federated follow/unfollow); branch protection required approvals on PR merges and direct-push rejection through a pre-receive hook; fork repositories using Git alternates; organizations with owner/admin/member roles and org-owned repositories; private account email, SMTP password reset, and password change with session revocation; WebAuthn passkeys (ES256) for registration and login; federated remote label, milestone, and assignee operations; in-app notification center with unread counts, @mentions, and federated event notifications; repository releases attached to Git tags (draft/publish, pre-release, notes); repository webhooks with HMAC-SHA256 signatures, event filters (issues, pull requests, releases, push), delivery history, retries/dead-letter, and test pings; stars and repository topics (searchable in Explore and global search); global search across repositories, issues/pull requests, and users; active browser session management (list/revoke/revoke others); instance-admin user controls (promote/demote/disable/enable with last-admin protection and session/token revocation); pull request closing keywords (`Closes #N`, `Fixes #N`, `Resolves #N`) that auto-close linked issues on merge; commit statuses/checks API (`POST/GET .../commits/{sha}/status(es)`) and branch-protection required status checks; scoped personal access tokens (`api` / `git` scopes, optional expiry); release assets (multipart upload, download counting, draft visibility, delete); PR conversation comments with optional file/line anchoring and notifications/webhooks; protected tag patterns enforced by the pre-receive hook; repository archive (read-only mode enforced by hooks and write guards); Git LFS Batch API with SHA-256 verified object storage and file locking (`/info/lfs/locks`, `git lfs lock/unlock`); repository branch creation/deletion API and UI controls; label editing/deletion API and repository settings UI; cross-repository code search across accessible repositories; FIFO merge queue with serialized branch-protection-aware merging; CODEOWNERS-based required owner approvals; pull request auto-merge (merges automatically when required checks/approvals pass); 1-hour remote key cache refresh; application rate limiting with selectable `memory` or shared PostgreSQL backend.

### Release Assets and PR Comments

- Release writers can upload assets to a release (`POST /api/v1/repos/{owner}/{repo}/releases/{id}/assets`, multipart field `file`, max 100 MB) and list them via the release detail/assets endpoints. Downloads stream with `Content-Disposition: attachment`, increment `downloadCount`, and hide assets of draft releases from non-writers. Deleting a release removes its asset directory.
- Pull requests include a `comments` list and support `GET/POST /api/v1/repos/{owner}/{repo}/pulls/{number}/comments` plus `PATCH/DELETE .../comments/{id}`. Comments can carry optional `path`, `line`, and `side` (`new`/`old`) metadata anchored to the PR head SHA. Comments emit notifications and webhook events (`pull_request.comment`) and are shown in the PR detail conversation panel.

### Commit Statuses and Required Checks

- Repository writers can post CI-style statuses: `POST /api/v1/repos/{owner}/{repo}/commits/{sha}/statuses` with `{ "context": "ci/build", "state": "pending|success|failure|error", "description": "...", "targetUrl": "https://..." }`. The latest status per `(sha, context)` is upserted; `GET .../commits/{sha}/status` returns the combined state and all contexts.
- Pull request responses include `checks` and `checksState`. Branch protection rules can require status check contexts (`requiredChecks`); merging is blocked with `409 required_checks_pending` until every required check on the current PR head SHA is `success`.
- Personal access tokens now support `scopes: ["api"]` and/or `["git"]` and optional `expiresInDays`. API bearer authentication requires the `api` scope; HTTP Git Basic authentication requires `git`. Existing callers that omit scopes receive both scopes.

### Stars, Topics, Search, Sessions, and Admin Controls

- **Stars** — `POST/DELETE /api/v1/repos/{owner}/{repo}/star` and `GET .../star`; repository responses include `stars` and `viewerStarred`, and `GET /api/v1/user/starred` lists a user's starred repositories. The repository header has a one-click star button.
- **Topics** — repository admins can set up to 10 lowercase topics (`[a-z0-9][a-z0-9-]{0,34}`) in repository settings; topics are shown on the repository header, matched by Explore search, and matched by global repository search.
- **Global search** — `GET /api/v1/search?q=...&type=all|repositories|issues|users` searches accessible repositories, issues/pull requests in accessible repositories, and local users. The `/search` page offers tabs and cross-links.
- **Session management** — **Settings → Active sessions** lists unexpired browser sessions with user agent, IP, timestamps, and a current-session marker; users can revoke individual sessions or sign out all other sessions (`GET /api/v1/user/sessions`, `DELETE /api/v1/user/sessions/{id}`, `POST /api/v1/user/sessions/revoke-others`). Disabling a user deletes sessions and revokes API tokens.
- **Admin user controls** — `PATCH /api/v1/admin/users/{username}` with `isAdmin` and/or `disabled`; admins cannot demote/disable themselves or remove the last active administrator. The Admin page lists active/disabled users and provides Promote/Demote and Disable/Enable actions.
- **PR closing keywords** — merging a pull request whose title or body contains `Closes #N`, `Fixes #N`, or `Resolves #N` automatically closes matching open issues in the same repository and records audit entries.

### Notifications, Releases, and Webhooks

- **Notifications** — local actors receive in-app notifications for issue/PR creation, comments, reviews, merges, close/reopen, assignee/milestone changes, `@username` mentions, and federated events on local repositories. The header bell polls the unread count, and `/notifications` lists, filters, marks read, and deletes notifications.
- **Releases** — repository writers can attach release notes to existing Git tags (`POST /api/v1/repos/{owner}/{repo}/releases`), keep drafts visible only to writers, mark pre-releases, publish drafts, update notes, and delete releases. The repository **Releases** tab provides the UI.
- **Webhooks** — repository admins can register HTTP(S) endpoints for `issues`, `pull_requests`, and `releases`. Deliveries are signed with `X-Nexora-Signature: sha256=HMAC(secret, body)` plus `X-Nexora-Event` and `X-Nexora-Delivery`, retried with exponential backoff, moved to dead-letter after 6 attempts, visible in the UI with manual retry, and testable with a ping. SSRF protections reject non-public targets unless `federation_allow_private_networks` is enabled for local development/tests.

See [`docs/PLAN.md`](docs/PLAN.md) for the roadmap, [`protocol/np/v1/spec.md`](protocol/np/v1/spec.md) for the protocol, and [`docs/adr/0001-np1-authority-private-federation-pr-objects.md`](docs/adr/0001-np1-authority-private-federation-pr-objects.md) for the key design decisions.

## Repository Layout

```text
cmd/nexora/             Server entry point
internal/               Go packages
web/                    React + Vite + TypeScript frontend
protocol/np/v1/         Language-independent specification, JSON Schemas, test vectors
migrations/             PostgreSQL migrations
docs/                   Plan, ADRs, architecture notes
configs/                Example configuration
scripts/                Development and verification scripts
tests/                  Integration and conformance tests
```

## Development Requirements

- Go 1.27+
- Node.js 24+ and npm
- Git 2.55+ (including `git-http-backend`)
- PostgreSQL 18+ (or a compatible version)

Docker and `make` are not required.

### Performance baseline

For a lightweight local sample of process memory/CPU and `/healthz` latency, run `scripts/benchmark.sh` (Linux) or `scripts/benchmark.ps1` (Windows PowerShell). Reference idle measurements, VPS sizing guidance, storage growth notes, and full methodology are documented at <https://nexora-gt.github.io/docs/performance/>. These are sanity-check tools, not a full load generator.

## Quick Start

Official documentation (setup, relay, Cloudflare Tunnel, configuration, operations): <https://nexora-gt.github.io/docs/>.

### Option A: Docker Compose (fastest)

```bash
docker compose up --build -d
```

Open <http://localhost:8080> and register the first account (it becomes the instance administrator). PostgreSQL, migrations, the Web UI, and the Go binary are all built/started automatically. Stop with `docker compose down`.

Customize with environment variables or `.env` (`NEXORA_EXTERNAL_URL`, `NEXORA_PORT`, `POSTGRES_PASSWORD`, `NEXORA_TRUSTED_PROXIES`, `NEXORA_RELAY_URL`, ...). For production, change `POSTGRES_PASSWORD` and put the service behind Caddy/nginx or Cloudflare Tunnel. See [`docs/OPERATIONS.md`](docs/OPERATIONS.md).

### Option B: Native quickstart script (Go + Node.js + PostgreSQL)

Requires Go 1.27+, Node.js 24+, Git, and a reachable PostgreSQL database.

```bash
psql -U postgres -c "CREATE USER nexora WITH PASSWORD 'nexora' CREATEDB;"
psql -U postgres -c "CREATE DATABASE nexora_dev OWNER nexora;"

./scripts/quickstart.sh
```

Windows PowerShell:

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\quickstart.ps1
```

The script builds the frontend and binary (`bin/nexora` / `bin/nexora.exe`) and starts Nexora using `NEXORA_DATABASE_URL`, `NEXORA_EXTERNAL_URL`, `NEXORA_LISTEN_ADDR`, `NEXORA_DATA_DIR` (defaults work for a local PostgreSQL on `127.0.0.1:5432`). If `configs/nexora.local.json` exists it is passed as `--config`; environment variables override file values. Use `--build-only` / `-BuildOnly` to build without starting.

### Manual native build

#### 1. Build the frontend

```bash
cd web
npm install
npm run build
cd ..
```

#### 2. Prepare PostgreSQL

Either use an existing PostgreSQL server or create a local development cluster. Example with an existing cluster:

```bash
psql -U postgres -c "CREATE USER nexora WITH PASSWORD 'nexora' CREATEDB;"
psql -U postgres -c "CREATE DATABASE nexora_dev OWNER nexora;"
psql -U postgres -c "CREATE DATABASE nexora_test OWNER nexora;"
```

With the PostgreSQL 18 binaries on Windows and no password for a local cluster, a self-contained cluster can be initialized with:

```powershell
& "C:\Program Files\PostgreSQL\18\bin\initdb.exe" -D "D:\Nexora\var\pgdata" -U postgres -A trust --encoding=UTF8 --locale=C
& "C:\Program Files\PostgreSQL\18\bin\postgres.exe" -D "D:\Nexora\var\pgdata" -p 55432 -h 127.0.0.1
```

Then in another terminal:

```bash
psql -h 127.0.0.1 -p 55432 -U postgres -d postgres -c "CREATE DATABASE nexora_dev;"
psql -h 127.0.0.1 -p 55432 -U postgres -d postgres -c "CREATE DATABASE nexora_test;"
```

#### 3. Configure and run

```bash
cp configs/nexora.example.json configs/nexora.local.json
# edit database_url, data_dir, external_url, and listen_addr as needed
go run ./cmd/nexora --config configs/nexora.local.json
```

Open the configured `external_url` (default <http://localhost:8080>) and register the first account. The first account becomes the instance administrator. Registration can be disabled in the configuration.

The server applies embedded SQL migrations on startup and generates the instance key on first run. Keep `external_url` stable: actor URIs and federation key IDs are derived from it.

### Clone and push over Git

Create a personal access token in **Settings**, then clone over HTTPS:

```bash
git clone http://alice:<token>@localhost:8080/alice/project.git
```

For private repositories, Git receives an authentication challenge and requires the token. Unauthenticated API/HTML requests to private repositories return 404.

For SSH access, add an OpenSSH public key in **Settings → SSH keys** and use:

```bash
git clone ssh://git@localhost:2222/alice/project.git
```

The SSH server listens on `ssh_listen_addr` (default `127.0.0.1:2222`) and generates a host key at `ssh_host_key_file` on first start. Put it behind the public interface/firewall as appropriate; SSH clients authenticate as local users with registered keys.

## Testing

```bash
# Unit + protocol schema tests
go test ./...

# Frontend typecheck + production build
cd web && npm run build && cd ..

# PostgreSQL + real Git + HTTP integration tests
export NEXORA_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:55432/nexora_test?sslmode=disable'
go test -count=1 -tags=integration ./tests -v

# Everything
./scripts/check.sh        # Git Bash
./scripts/check.ps1       # PowerShell
```

The core integration test resets the `public` schema of the test database; the federation and private-federation tests create and reset `*_fed_a` and `*_fed_b` databases from the same server. All refuse URLs whose database name does not contain `test`. The integration suite covers single-instance core flows, public issue/comment and PR federation (including federated issue deletion, remote label/milestone/assignee updates, PR head updates, and federated repository follow/unfollow delivery), remote document resolution, key rotation, online keyring master key rotation, replay/tamper/duplicate/block handling, private grants, unauthorized private activity rejection, TTL cleanup, private-source PR creation/update via bundle capability, streaming bundle transfer, revocation purge with acknowledgement, offline master key rotation, draft PRs, squash/rebase merges, Explore search, issue templates, milestones, admin APIs, branch protections and direct-push rejection, forks with alternates, code search/blame/file history, PostgreSQL shared rate limiting, SSH clone/push, organizations, email/password reset and password change, passkeys, relay federation (including private repository events), notifications (including remote-triggered notifications), releases, webhooks, stars, topics, global search, session management, admin user controls, PR closing-keyword auto-close, release assets, PR comments, commit statuses/required checks, scoped PATs, Git LFS locking with real `git lfs lock/unlock`, and branch/label management.

## Public Federation (NP/1)

The server starts an outbox worker automatically. Public federation includes:

- `GET /.well-known/nexora`, `/.well-known/webfinger`, `/nodeinfo/2.1`
- `POST /federation/v1/inbox` — verifies the instance HTTP signature, actor signature for activities, nonce/timestamp, instance block, event ID deduplication, and local authority
- `POST /api/v1/federation/activities` — authenticated local actor creates a signed activity targeting a remote object
- `GET /api/v1/federation/events` — lists processed inbound events (public, plus private events allowed by active remote grants)
- `GET /api/v1/federation/resolve?uri=...` — fetch a remote public Actor/Repository NP document through the SSRF-safe client
- Federation console UI (`/federation`) — resolve remote resources, compose/send activities, and inspect received events (public and grant-filtered private)
- Supported remote activities include `issue.create/update/comment/close/reopen/delete` and `pull_request.create/update/review/close`; `pull_request.update` can move the pinned head to a new descendant commit fetched from the source
- `GET/POST /api/v1/admin/instance-blocks`, `DELETE /api/v1/admin/instance-blocks/{domain}` — instance administrator block controls
- Application-level per-IP token-bucket rate limits for API, auth, and federation endpoints

Cross-instance pull request creation requires the source repository to be a public remote repository. The target instance fetches the source ref over Git Smart HTTP and pins the base/head commits under `refs/nexora/pr/<id>/*`, so the PR continues to work after the source repository is deleted or becomes unavailable.

### Private Federation

Private repositories are only federated through explicit local grants:

- `GET/POST /api/v1/repos/{owner}/{repo}/grants` — list or grant remote actor `read` / `write` access (local owner/admin only; private repositories)
- `DELETE /api/v1/repos/{owner}/{repo}/grants?actor=...&reason=...` — revoke a grant, invalidate capabilities, queue a private `repository.revoke` event
- Private events are delivered only to instances hosting granted actors, carry `visibility: "private"`, and are cached on the recipient with `private_cache_ttl_hours`
- Revocation causes the recipient to revoke local access, purge cached private events when no grants remain, and return `repository.revoke.ack`
- `GET /federation/v1/git/bundles` — signed, capability-scoped Git bundle download for private-source PRs (capability bound to repository, pinned commit, target instance, and 15-minute expiry)
- Private-source PR creation requires explicit `confirmPublish: true` when the target repository is public
- `POST /api/v1/admin/federation/cleanup` — purge expired private cache rows
- `POST /api/v1/user/keys/rotate` and `POST /api/v1/admin/keys/instance/rotate` — rotate actor and instance Ed25519 keys
- `POST /api/v1/admin/keys/master/rotate` — zero-downtime online master key rotation using the keyring file; old keys stay in the keyring while all stored keys are re-encrypted with the new primary key
- `nexora --config ... --rotate-master-key` — offline single-key rotation (service stopped) that re-encrypts all stored private keys and writes a timestamped backup
- Remote key caches are refreshed after 1 hour, so key rotation/revocation propagates with a bounded window

### Relay Federation

Instances behind NAT or without public inbound ports can federate through a relay server (source: `Nexora-relay-public`, protocol `np-relay/1`):

1. Configure `relay_url` (and optionally `relay_registration_token` / `relay_token_file`) in the Nexora config.
2. Register the instance once: `nexora --config ... --register-relay` (writes the relay token to `relay_token_file`, mode `0600`).
3. Restart Nexora. It long-polls the relay for tunneled requests and routes its federation HTTP requests through the relay first, falling back to direct HTTPS if the relay cannot route them.

The relay forwards original method, path, headers, and body verbatim. NP/1 signatures, actor signatures, replay protection, and local permissions are still verified by the receiving instance. The relay cannot authorize actions; note that a relay operator can see forwarded payloads, so use a trusted/self-hosted relay for private repositories. See [`docs/OPERATIONS.md`](docs/OPERATIONS.md#9-relay-federation).

See [`docs/OPERATIONS.md`](docs/OPERATIONS.md) for deployment, backup/restore, key rotation, grant/revocation, and retention procedures.

## Security Model

Federation signatures establish **authenticity** (who sent a message); local permissions establish **authorization** (whether the operation is permitted). They are verified separately. Remote actors may receive at most `Read` or `Write` access to a repository. Ownership and administrative control always remain local.

Private repositories are excluded from discovery and public listings. Their events will be delivered only to explicitly granted instances. Already-cloned Git data cannot be recalled — this limitation is documented in the protocol specification. Internal PR refs (`refs/nexora/pr/*`) are hidden from Git advertisements and protected by a pre-receive hook.

## License

Copyright (C) 2026 The Nexora Authors

This program is free software: you can redistribute it and/or modify it under the terms of the GNU Affero General Public License as published by the Free Software Foundation, either version 3 of the License, or (at your option) any later version.

See [`LICENSE`](LICENSE) for the full license text.
