# Nexora Operations Guide

This guide covers deploying, backing up, rotating keys, and operating a Nexora instance with public and private federation enabled.

## 1. Deployment Topology

Nexora is a single Go binary backed by PostgreSQL and the system Git CLI.

- Terminate TLS at a reverse proxy (Caddy, nginx, or a load balancer).
- Run `nexora` behind the proxy on `127.0.0.1:8080` (or another local address).
- Set `external_url` to the public HTTPS origin, for example `https://forge.example`. It must not include a path.
- Keep `external_url` stable: actor URIs, repository URIs, and instance key IDs are derived from it.

### Required runtime dependencies

- Git (with `git-http-backend` in `git --exec-path`)
- CA certificates for outbound HTTPS federation
- A writable data directory (`data_dir`) containing:
  - `repos/<repository-uuid>.git` — bare repositories
  - `master.key` — 32-byte key-encryption master key
  - temporary bundle/capability directories

### Example Caddyfile

```caddyfile
forge.example {
    reverse_proxy 127.0.0.1:8080
}
```

Do not expose the Go process directly to the internet without TLS. Federation enforces HTTPS for remote targets when `federation_allow_private_networks` is `false` (the production setting).

### Cloudflare Tunnel

Nexora is designed to run behind Cloudflare Tunnel (`cloudflared`) as well as a traditional reverse proxy. An example ingress file is provided at `configs/cloudflared.example.yml`:

```yaml
tunnel: <TUNNEL-UUID>
credentials-file: /etc/cloudflared/<TUNNEL-UUID>.json
ingress:
  - hostname: forge.example
    service: http://127.0.0.1:8080
  - service: http_status:404
```

Set `external_url` to the public HTTPS hostname (`https://forge.example`) and bind `listen_addr` to `127.0.0.1:8080` (or `0.0.0.0:8080` inside a container). Cloudflare terminates TLS at the edge and forwards plain HTTP to the origin. `external_url` remains the single canonical origin for all security-sensitive values:

- session cookie `Secure` flag and HSTS
- WebAuthn passkey RP ID and expected origin
- WebFinger/NodeInfo discovery, actor/repository URIs, and clone URLs
- NP/1 `@target-uri` / `@authority` signature reconstruction (incoming signatures are verified against `external_url`, not the proxy's `Host` or scheme)

Do not configure `external_url` as `http://localhost` when the public site is HTTPS: passkeys, cookies, and federation links would point at the wrong origin.

#### Client IP and trusted proxies

Behind Cloudflare Tunnel every local request appears to come from `cloudflared` (usually `127.0.0.1`). Nexora resolves the real client IP only when the immediate peer is in `trusted_proxies` (default `127.0.0.1/32` and `::1/128`), in this order:

1. `CF-Connecting-IP`
2. `True-Client-IP`
3. `X-Forwarded-For` (right to left, skipping trusted proxy hops)
4. `Forwarded` (`for=...`)
5. `X-Real-IP`

Forwarding headers from untrusted peers are ignored, so a directly exposed instance cannot be tricked into trusting spoofed headers. The resolved IP is used for the API/auth/federation rate limiters, session records, and audit logs. If `cloudflared` runs in Docker and connects to the host over a bridge network, add that bridge subnet explicitly, for example:

```json
"trusted_proxies": ["127.0.0.1/32", "::1/128", "172.16.0.0/12"]
```

Set `NEXORA_TRUSTED_PROXIES` (comma-separated IPs/CIDRs) to override; an empty value trusts no proxy headers. If Cloudflare connects directly to the origin via proxied DNS instead of Cloudflare Tunnel, add Cloudflare's published edge IP ranges to `trusted_proxies` instead of loopback.

#### Cloudflare edge notes

- **Challenges and bot protection**: do not apply Browser Integrity Check, Bot Fight Mode, Super Bot Fight Mode, or managed challenges to `/federation/*`, `/.well-known/*`, `/*.git/*`, `/healthz`, or relay endpoints. Federation, `git`, and relay clients are non-browser HTTP clients and cannot solve challenges. Use Cloudflare WAF rate limiting or custom rules instead.
- **Header rewriting**: do not use Transform Rules to add, remove, or rewrite NP/1 signature headers (`Signature-Input`, `Signature`, `Content-Digest`, `Date`, `Nexora-Nonce`, `Nexora-Actor-Signature`), and avoid URL rewrite/query-normalization rules on signed federation paths. Signature verification covers method, target URI, authority, and these headers end to end.
- **Caching**: dynamic responses under `/api/`, `/federation/`, `/.well-known/`, `/healthz`, and `/nodeinfo/`, plus all Git Smart HTTP and LFS endpoints, are sent with `Cache-Control: no-store`; keep Cloudflare cache rules bypassing those paths and `*.git/*`. Hashed frontend assets under `/assets/` are safe to cache.
- **Timeouts and streaming**: Cloudflare returns `524` after roughly 100 seconds without a response. Git Smart HTTP and LFS responses stream through the tunnel; relay long polling is capped at 60 seconds (`long_poll_seconds`) and tunnel requests at 60 seconds (`request_timeout_seconds`). Nexora's Git/LFS HTTP handlers have no artificial response timeout.
- **Upload limits**: Cloudflare's HTTP proxy enforces an account-plan request body limit (commonly 100 MB on Free/Pro). This can be lower than Nexora's Git push limit (128 MiB), release asset limit (100 MB), or LFS object limit (2 GiB); keep objects under the edge limit or upload over a non-proxied path when needed.
- **Passkeys**: use a stable HTTPS hostname without a path. The browser origin must exactly match `external_url`.
- **SSH**: Cloudflare's HTTP ingress does not carry Git-over-SSH. Expose the SSH listener separately or use a separate Cloudflare Tunnel TCP/`ssh://` ingress and `cloudflared access ssh`; the SSH listener stays on `ssh_listen_addr`.
- **Relay**: the same rules apply to `Nexora-relay-public`; see its README for its Cloudflare Tunnel ingress example and admin-page exposure guidance.

### Example systemd unit

```ini
[Unit]
Description=Nexora federated Git forge
After=network-online.target postgresql.service
Wants=network-online.target

[Service]
User=nexora
Group=nexora
WorkingDirectory=/opt/nexora
ExecStart=/usr/local/bin/nexora --config /etc/nexora/nexora.json
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ReadWritePaths=/var/lib/nexora

[Install]
WantedBy=multi-user.target
```

## 2. Configuration

Configuration is loaded from a JSON file (`--config`) and can be overridden with `NEXORA_*` environment variables.

| Setting | Environment | Notes |
|---|---|---|
| `external_url` | `NEXORA_EXTERNAL_URL` | Stable public origin; HTTPS in production |
| `listen_addr` | `NEXORA_LISTEN_ADDR` | Bind behind the reverse proxy |
| `database_url` | `NEXORA_DATABASE_URL` | PostgreSQL connection string |
| `data_dir` | `NEXORA_DATA_DIR` | Git storage and runtime data |
| `master_key_file` | `NEXORA_MASTER_KEY_FILE` | Defaults to `<data_dir>/master.key` |
| `registration_enabled` | `NEXORA_REGISTRATION_ENABLED` | Can be disabled after bootstrap |
| `private_cache_ttl_hours` | `NEXORA_PRIVATE_CACHE_TTL_HOURS` | Default 24 hours for private event cache |
| `api_rate_limit_per_minute` | `NEXORA_API_RATE_LIMIT_PER_MINUTE` | Per-IP API token bucket; default 600; `0` disables |
| `auth_rate_limit_per_minute` | `NEXORA_AUTH_RATE_LIMIT_PER_MINUTE` | Per-IP login/register bucket; default 30; `0` disables |
| `federation_rate_limit_per_minute` | `NEXORA_FEDERATION_RATE_LIMIT_PER_MINUTE` | Per-IP federation bucket; default 300; `0` disables |
| `rate_limit_backend` | `NEXORA_RATE_LIMIT_BACKEND` | `memory` (default, per process) or `postgres` (shared fixed-window buckets in `rate_limit_buckets`) |
| `ssh_listen_addr` | `NEXORA_SSH_LISTEN_ADDR` | SSH Git listener; default `127.0.0.1:2222`; empty disables SSH |
| `ssh_host_key_file` | `NEXORA_SSH_HOST_KEY_FILE` | Defaults to `<data_dir>/ssh_host_ed25519_key`; generated on first start |
| `federation_allow_private_networks` | `NEXORA_FEDERATION_ALLOW_PRIVATE_NETWORKS` | Must be `false` in production; only for local tests |
| `smtp_host` / `smtp_port` | `NEXORA_SMTP_HOST` / `NEXORA_SMTP_PORT` | Outbound SMTP for password reset mail; port defaults to 587 (STARTTLS when advertised) |
| `smtp_username` / `smtp_password` | `NEXORA_SMTP_USERNAME` / `NEXORA_SMTP_PASSWORD` | SMTP credentials (optional for unauthenticated relays) |
| `smtp_from` | `NEXORA_SMTP_FROM` | Sender address; defaults to `noreply@<domain>` |
| `password_reset_ttl_minutes` | `NEXORA_PASSWORD_RESET_TTL_MINUTES` | Reset link lifetime; default 60 minutes; reset links are single-use |
| `password_reset_return_token` | `NEXORA_PASSWORD_RESET_RETURN_TOKEN` | Development/testing only; returns the reset token in the API response. Never enable in production |
| `relay_url` | `NEXORA_RELAY_URL` | Optional Nexora relay URL (`http(s)://host[:port]`); enables relay tunnel transport |
| `relay_token` | `NEXORA_RELAY_TOKEN` | Relay instance token (inline, optional; prefer `relay_token_file`) |
| `relay_token_file` | `NEXORA_RELAY_TOKEN_FILE` | Defaults to `<data_dir>/relay.token`; written by `--register-relay` with mode `0600` |
| `relay_registration_token` | `NEXORA_RELAY_REGISTRATION_TOKEN` | Shared relay registration token, used only by `--register-relay` |
| `trusted_proxies` | `NEXORA_TRUSTED_PROXIES` | Comma-separated IPs/CIDRs of trusted reverse proxies for `CF-Connecting-IP`/`X-Forwarded-For` client-IP resolution; default `127.0.0.1/32,::1/128`; empty trusts no forwarding headers |
| `external_url` (relying-party domain) | `NEXORA_EXTERNAL_URL` | Passkey RP ID is derived from this host; use HTTPS and a stable domain in production |

The first registered account becomes the instance administrator. It is recommended to disable open registration (`registration_enabled: false`) after creating the administrator and any initial users.

Migrations in `migrations/` are embedded in the binary and applied automatically at startup.

## 3. Backup and Restore

### What must be backed up

1. PostgreSQL database (metadata, grants, audit logs, outbox/inbox queues, keys).
2. `data_dir/repos/` (bare Git repositories and hidden PR refs) plus the SSH host key file under `data_dir`.
3. `master.key` (or the file configured by `master_key_file`), stored separately from the data it encrypts. After an online rotation this file is a JSON keyring containing the primary key and retained old keys.
4. Configuration file.

The database and Git repositories must be backed up together. Pause writes (stop the service) or use a filesystem snapshot so that refs and their database records are consistent.

### Backup example (service stopped)

```bash
systemctl stop nexora
pg_dump -Fc -U nexora -d nexora_prod -f /backup/nexora-$(date +%F).dump
tar -C /var/lib -czf /backup/nexora-data-$(date +%F).tar.gz nexora
install -m 600 /backup/nexora-master.key /backup/nexora-master.key.bak
systemctl start nexora
```

Store the master key in a separate secure location (secrets manager or offline encrypted storage). Losing it makes stored actor and instance private keys undecryptable.

### Restore example

```bash
systemctl stop nexora
# Create an empty database, then restore:
pg_restore --clean --if-exists -U nexora -d nexora_prod /backup/nexora-YYYY-MM-DD.dump
tar -C /var/lib -xzf /backup/nexora-data-YYYY-MM-DD.tar.gz
# Restore master.key if it was lost or the data directory was replaced.
systemctl start nexora
curl -fsS https://forge.example/healthz
```

After restore, verify `/.well-known/nexora`, repository clone/push, and the federation delivery queue (`deliveries` table).

## 4. Key Management and Rotation

### Master key

- Used to encrypt actor and instance Ed25519 private keys with AES-256-GCM. Ciphertexts are tagged with a key id (`NXK1` envelope); legacy untagged single-key ciphertexts remain decryptable.
- Never expose it via HTTP or logs. Restrict file permissions to the service account (`0600`).
- **Online rotation (zero downtime).** Call `POST /api/v1/admin/keys/master/rotate` as the instance administrator (CSRF protected). The server generates a new primary key, writes it to the keyring file while retaining old keys, atomically replaces the file, then re-encrypts every stored actor and instance private key in one database transaction. The old key stays in the keyring so in-flight ciphertexts and legacy values remain decryptable; no restart is needed. A timestamped backup (`master.key.bak-YYYYMMDD-HHMMSS`) is written next to the keyring file before replacement. The response reports the new key id and the number of re-encrypted keys. If re-encryption fails, the rotated keyring remains active and safe; retry or run the offline command in a maintenance window.
- **Offline rotation (maintenance window).** The single-key command remains available:

```bash
systemctl stop nexora
nexora --config /etc/nexora/nexora.json --rotate-master-key
systemctl start nexora
```

The command verifies the current keyring against the active instance key, re-encrypts every stored actor and instance private key in a single database transaction, writes a timestamped backup of the old key file, and atomically replaces the key file with a legacy single-key file. If the transaction fails, it restores the old key file.
- After a successful online rotation, all ciphertexts are encrypted with the new primary key. Old keys remain in the JSON keyring for recovery/rollback; keep the keyring file as sensitive as the old single key file.

### Actor key rotation

`POST /api/v1/user/keys/rotate` (authenticated user, CSRF protected for cookie sessions) creates a new `key-N+1` Ed25519 actor key and marks previous keys revoked. Subsequent activities are signed with the new key. Remote instances that cached the old key fetch the updated actor document when they see the new key ID.

### Instance key rotation

`POST /api/v1/admin/keys/instance/rotate` (instance administrator) creates a new instance signing key and marks older instance keys revoked. Subsequent deliveries and signed federation requests use the new key. Peers resolve the new key via `/.well-known/nexora`.

Operational notes:

- Rotate instance keys during a low-traffic window.
- Remote peers cache instance keys for 1 hour; unknown key IDs trigger a discovery refresh immediately, and expired cached keys are re-fetched from discovery and must still match the advertised key ID. Actor keys are similarly re-validated against the actor document after 1 hour. Revocation of an already-distributed old key is therefore eventually consistent with a bounded cache window; shorten the window at peers if your threat model requires it.
- Audit entries `actor.key.rotate` and `instance.key.rotate` record both rotations.

## 5. Private Federation Operations

### Granting access

1. Repository owner/admin opens repository **Settings → Remote federation grants**, or calls:

```http
POST /api/v1/repos/{owner}/{repo}/grants
Content-Type: application/json

{"actor":"https://other.example/users/alice","role":"write","expiresAt":"2027-01-01T00:00:00Z"}
```

2. The owning instance stores the grant in `repository_grants`, queues a private `repository.grant` event, and delivers it only to the actor's home instance.
3. The home instance records the grant in `remote_repository_grants` and can now cache private events for that repository. Only the granted actor can see those cached events through the API/UI.

Remote actors can hold `read` or `write` only. Ownership and `admin` always remain local.

### Revoking access

Use **Settings → Remote federation grants → Revoke**, or:

```http
DELETE /api/v1/repos/{owner}/{repo}/grants?actor=https%3A%2F%2Fother.example%2Fusers%2Falice&reason=offboarding
```

On revocation the owning instance:

- revokes the grant immediately;
- revokes all `federation_capabilities` for that repository and actor;
- sends a private `repository.revoke` event to the actor's home instance;
- stops including that instance in future private event deliveries.

The home instance:

- marks its remote grant revoked;
- if no other active grant remains for that repository, deletes cached private inbox events for it;
- sends a private `repository.revoke.ack` event back to the owning instance;
- rejects subsequent private events for the repository.

### Retention and purge

- Private inbox events carry `expires_at = now() + private_cache_ttl_hours`.
- Expired private events are hidden from the events API immediately and are removed by the cleanup task.
- Administrators can force cleanup:

```http
POST /api/v1/admin/federation/cleanup
```

The response contains `purgedEvents`.
- Private Git capabilities (`pr.fetch`) expire after 15 minutes and are revoked when the granting actor's grant is revoked.
- Audit actions include `repository.grant`, `repository.revoke`, `remote.repository.grant`, `remote.repository.revoke`, and `repository.revoke.ack`.

### Important limitations

- Data already cloned or exported by a remote party cannot be recalled. Revocation stops future access and purges federation caches, but cannot erase client-side copies.
- A pull request from a private source repository to a public target makes the proposed commits visible through the PR and, if merged, permanently part of the public target history. Creation requires `confirmPublish: true`/explicit confirmation.
- A home instance that is permanently offline cannot acknowledge revocation or purge its cache. The owning instance records the pending revocation and continues refusing new deliveries.
- Git bundle capabilities are scope-limited to one repository, ref/commit, target instance, and purpose; tokens are stored hashed at the owning instance.

## 6. Instance Blocks and Moderation

Instance administrators can block federated origins:

```http
POST /api/v1/admin/instance-blocks
{"origin":"https://bad.example","reason":"spam"}
```

Blocked origins receive `403` on inbox requests and are skipped for outbound deliveries. List and remove blocks with `GET /api/v1/admin/instance-blocks` and `DELETE /api/v1/admin/instance-blocks/{domain}`.

## 7. Security Operations

- **SSRF**: In production, federation fetches require HTTPS and reject loopback, private, link-local, CGNAT, benchmark, multicast, and reserved ranges. Never enable `federation_allow_private_networks` in production.
- **Replay protection**: Signed requests use timestamps and origin-scoped nonces. Event IDs are deduplicated in `inbox_events`.
- **Authenticity vs authorization**: Incoming requests are verified before local grants/ACLs are applied. Signatures never grant administrative rights.
- **Performance**: Use `psql` indexes already provided; monitor `deliveries` rows with `status = 'dead'` and `inbox_events` rows with `status = 'rejected'`/error messages. Git bundle capabilities are streamed through temporary files rather than held entirely in memory.
- **Rate limiting**: The application applies per-IP limits to `/api/` (default 600/min), `/api/v1/auth/login` and `/register` (30/min), and `/federation/` (300/min), returning `429` with `Retry-After`. Configure or disable these with the `*_rate_limit_per_minute` settings. Set `rate_limit_backend: "postgres"` to share fixed-window buckets across multiple Nexora processes; the default `memory` backend is per process. Behind Cloudflare Tunnel or another reverse proxy, keep `trusted_proxies` accurate so limits key on the real client IP rather than the proxy address. Add reverse-proxy limits as a second layer for hostile traffic.
- **SSH Git access**: The SSH listener (`ssh_listen_addr`) accepts only `git-upload-pack` / `git-receive-pack` commands for repositories the authenticated local user can read/write; it does not provide shell access. Users register keys under Settings → SSH keys. Back up the SSH host key with the data directory; replacing it changes the host fingerprint clients see. Firewall or proxy the SSH port separately from HTTP(S).
- **Branch protection**: Protection rules require a minimum number of distinct approving reviews on the PR's current head commit before the merge endpoint permits a merge (stale approvals on older head commits do not count). This is a merge gate; direct Git pushes are governed by repository Write permission, not by the branch-protection approval rule.
- **Forks**: Forks use Git alternates (`objects/info/alternates`) pointing at the source repository to avoid duplicating objects. Repository deletion is a soft delete that keeps source directories for alternates; do not manually delete a source repository directory while forks depend on it, or materialize/repack the fork before removing the source.
- **Audit log**: Query `audit_logs` for administrative actions, grant changes, merges, and key rotations.

## 8. Container Packaging

A multi-stage `Dockerfile` and `compose.yaml` are provided for convenience. They build the React UI, embed it in the Go binary, and run with the system Git CLI.

```bash
docker build -t nexora:local .
docker compose up -d
```

Set a strong PostgreSQL password and a persistent volume for `/var/lib/nexora` (which includes `master.key` and Git repositories). Behind a TLS reverse proxy, set `NEXORA_EXTERNAL_URL` to the HTTPS origin.


## 8. Accounts, Passkeys, Organizations, and Interop

### Email and password reset

- Users can set a private email in **Settings → Account security** (`PUT /api/v1/user/email`); emails are never exposed in public actor documents.
- `POST /api/v1/auth/password-reset/request` accepts `{ "email": "..." }` and always returns `202` with the same message to avoid account enumeration. When SMTP is configured it sends a single-use link to `<external_url>/reset-password?token=...`; tokens expire after `password_reset_ttl_minutes`.
- `POST /api/v1/auth/password-reset/confirm` consumes the token, updates the password, and deletes all sessions for the account.
- Authenticated users can change their password with `PATCH /api/v1/user/password` (`currentPassword`, `newPassword`). The current browser session is preserved and all other sessions are revoked.
- `password_reset_return_token` is strictly a development/test switch for automated tests; leave it disabled in production and configure SMTP.

### Passkeys (WebAuthn)

- Passkeys use ES256 (P-256) credentials with `none` attestation and are stored as public keys only (`webauthn_credentials`); no external WebAuthn library is required.
- Registration: `POST /api/v1/user/passkeys/options` → browser `navigator.credentials.create()` → `POST /api/v1/user/passkeys` with `{ name, credential }`. `GET /api/v1/user/passkeys` lists metadata; `DELETE /api/v1/user/passkeys/{id}` removes one.
- Login: enter a username, choose **Sign in with a passkey** (`POST /api/v1/auth/passkey/options` → `navigator.credentials.get()` → `POST /api/v1/auth/passkey/login`). Challenges are single-use, expire after 5 minutes, and are bound to the actor and purpose.
- The relying-party ID is the host part of `external_url`; in production serve over HTTPS on a stable domain. `http://localhost` is acceptable for local browser testing, while IP-address origins may be restricted by some browsers.

### Organizations

- Local users can create organizations (`POST /api/v1/orgs`); the creator becomes `owner`. Roles are `owner`, `admin`, and `member`.
- Organization owners/admins can add, update, and remove local members via `/api/v1/orgs/{slug}/members`; the last owner cannot be demoted or removed.
- Organization-owned repositories use `owner: "<slug>"` on `POST /api/v1/repositories` (owner/admin required). Repository permissions combine organization membership (`owner` → owner, `admin` → admin, `member` → read) with explicit repository members. Remote actors still receive at most `read`/`write` grants.
- Note: the slug namespace is shared with usernames (`/orgs/{slug}` for org pages; org-owned repositories still live at `/{slug}/{repo}`).


## 9. Relay Federation

Nexora instances can connect to other instances through a **Nexora relay** (`Nexora-relay-public`, protocol `np-relay/1`) instead of requiring inbound public HTTPS. Each instance connects outbound to the relay; the relay tunnels original NP/1 HTTP requests and responses between registered instances.

### Relay server

Run the relay server from `Nexora-relay-public`:

```bash
go build -o nexora-relay ./cmd/nexora-relay
./nexora-relay --config configs/relay.example.json
```

Key settings: `listen_addr`, `external_url`, `data_dir`, `registration_token` (shared token required to register instances; set one on a public relay), long-poll/request timeouts, and body limits. The registry is stored in `<data_dir>/instances.json` with hashed instance tokens. Use HTTPS in production (reverse proxy, TLS load balancer, or Cloudflare Tunnel). The relay is also Cloudflare Tunnel friendly: long-polling stays below Cloudflare's 100-second timeout, the admin page is served separately at `/admin` with Bearer `admin_token` auth, and `trusted_proxies` lets admin telemetry report real client IPs from `CF-Connecting-IP`.

### Registering a Nexora instance

Set in the Nexora config:

```json
{
  "relay_url": "https://relay.example",
  "relay_registration_token": "shared-registration-secret",
  "relay_token_file": "/var/lib/nexora/relay.token"
}
```

Register once, then restart the service:

```bash
nexora --config /etc/nexora/nexora.json --register-relay
systemctl restart nexora
```

`--register-relay` calls `POST <relay_url>/relay/v1/instances/register` with the instance's canonical origin (`external_url`) and saves the one-time token to `relay_token_file` with mode `0600`. Keep `external_url` stable so the registered origin matches actor/repository URIs. To rotate the relay token, call `POST <relay_url>/relay/v1/instances/rotate-token` with the existing token and overwrite `relay_token_file`.

Instance administrators can also configure the relay at runtime from **Instance administration → Relay** (`GET/PUT/DELETE /api/v1/admin/relay`, `POST /api/v1/admin/relay/register`, `POST /api/v1/admin/relay/rotate-token`): enter the relay URL and registration token to register and connect immediately, paste an existing instance token, rotate the token, or disconnect. The URL and encrypted instance token are stored in `instance_relay_settings` (encrypted with the master key) and override config-file relay settings on restart; a disconnect row overrides a configured `relay_url` so the relay stays disabled until reconnected.

### Runtime behavior

- A background worker long-polls `POST /relay/v1/connect` and dispatches tunneled requests directly to the local HTTP handler. Only `/federation/v1/inbox` POSTs, `/federation/v1/git/bundles` GETs, and public GET documents can arrive through the tunnel; local `/api/` endpoints are unreachable.
- Outbound federation HTTP requests (discovery, signed actor/repository documents, inbox delivery, private bundle download) try the relay first and fall back to direct HTTPS when the relay cannot route the request (for example `target_not_registered` or a timeout). The request keeps its original NP/1 signature on both paths.
- Negotiated capability headers such as `Authorization` on `/federation/v1/git/bundles` are preserved through the tunnel.
- Relay-dispatched requests skip the per-IP API/federation rate limiter because all tunnel traffic arrives from the relay; rate limiting should be applied at the relay/proxy if needed.
- `GET /api/v1/instance` reports `relayUrl` and `relayEnabled`, and the Federation page shows when relay transport is active.

### Security boundary

The relay is an **untrusted transport**. It cannot forge or authorize NP/1 events: receiving instances verify HTTP signatures, actor signatures, content digests, nonces, and local repository permissions exactly as for direct federation. The relay sees forwarded request/response headers and bodies in transit, including private repository events; run a trusted or self-hosted relay for private repositories, and use HTTPS on every leg. Private Git bundle capabilities remain short-lived and bound to the target instance and pinned commit.

### Failure behavior

- If the relay is unreachable, outbound federation falls back to direct HTTPS; if both fail, the outbox retries with backoff and eventually dead-letters as usual.
- If a target instance is offline, the relay returns `target_timeout`; the sending outbox retries later.
- Pending tunnel requests are in-memory and expire after `request_ttl_seconds`; after a relay restart, instances reconnect automatically and outbox retries recover unsent deliveries.


## 10. Notifications, Releases, and Webhooks

### In-app notifications

- Local actors receive rows in `notifications` for repository activity: issue create/comment/update/close/reopen, label/milestone/assignee changes, pull request create/update/review/merge/close/ready, and `@username` mentions. Remote activities processed by the inbox use the same service hooks, so local repository owners and participants are notified about federated issues, comments, PRs, and reviews.
- Repository owners receive notifications unless they performed the action themselves. Organization-owned repositories notify all local organization members. Mention notifications resolve `@username` against local accounts.
- API: `GET /api/v1/notifications` (supports `unread=1`, `limit`, `offset`; returns `notifications` and `unreadCount`), `GET /api/v1/notifications/unread-count`, `POST /api/v1/notifications/{id}/read`, `POST /api/v1/notifications/read-all`, `DELETE /api/v1/notifications/{id}`.
- The header bell shows the unread count (polled every 30 seconds) and links to the `/notifications` page. Notifications are stored per actor and cascade-delete with the actor; there is no email delivery.

### Releases

- A release is attached to an existing Git tag (`refs/tags/<tagName>`); creating a release for a missing tag or duplicate tag is rejected (422/409). Names/tags are validated and release notes are stored verbatim.
- Draft releases are visible only to repository writers (`includeDrafts=1` requires write permission; anonymous/non-writer reads return 404 for drafts). Publishing a draft sets `published_at` once.
- API: `GET/POST /api/v1/repos/{owner}/{repo}/releases`, `GET/PATCH/DELETE /api/v1/repos/{owner}/{repo}/releases/{id}`. The repository **Releases** tab supports creating, publishing, and deleting releases. Release events also fan out to matching webhooks (`release.create`, `release.update`, `release.publish`, `release.delete`).

### Webhooks

- Repository admins configure webhooks at **Repository settings → Webhooks** or via:
  - `GET/POST /api/v1/repos/{owner}/{repo}/webhooks`
  - `PATCH/DELETE /api/v1/repos/{owner}/{repo}/webhooks/{id}`
  - `GET /api/v1/repos/{owner}/{repo}/webhooks/{id}/deliveries`
  - `POST /api/v1/repos/{owner}/{repo}/webhooks/{id}/deliveries/{deliveryId}/retry`
  - `POST /api/v1/repos/{owner}/{repo}/webhooks/{id}/ping`
- Event categories are `issues`, `pull_requests`, `releases`, and `push` (or `*`). Git pushes over HTTP or SSH emit `push` deliveries with `refUpdates` (`ref`, `oldSha`, `newSha`). Delivery payloads are JSON with `event`, `deliveryId`, `createdAt`, `repository`, `actor`, and the issue/PR/release snapshot (plus review/comment text where applicable).
- Requests include `Content-Type: application/json`, `X-Nexora-Event`, `X-Nexora-Delivery`, and `X-Nexora-Signature: sha256=<hex HMAC-SHA256(secret, raw_body)>`. Verify the signature against the raw request body before trusting the payload.
- Secrets are generated as `whsec_…` and returned only on creation or when `rotateSecret: true` is sent; list responses omit secrets. Rotate immediately if a secret leaks. Webhook endpoints are delivered through the same SSRF-safe HTTP client as federation, so private/link-local targets are rejected unless `federation_allow_private_networks` is enabled (development/tests only).
- A background worker claims due deliveries with `FOR UPDATE SKIP LOCKED`, retries network errors and 5xx/408/429 responses with exponential backoff (max 6 attempts), dead-letters permanent 4xx responses or exhausted attempts, and stores `last_status_code`, `last_error`, `attempts`, and timestamps for the UI/API. Manual retry requeues failed/dead/delivered deliveries immediately.
- Repository deletion cascades webhooks and delivery history. `EnqueuePing` lets operators confirm endpoint reachability and signature verification without waiting for repository activity.


## 11. Discovery, Sessions, and Administrative Controls

### Stars, topics, and global search

- `repository_stars` records local actor stars with uniqueness per `(repository_id, actor_id)`; star/unstar requires repository read access and a local actor. Repository documents include a `stars` count and `viewerStarred` when fetched with authentication.
- `repository_topics` stores up to 10 normalized topics per repository; admins update them through `PATCH /api/v1/repos/{owner}/{repo}` with `topics: ["..."]`. Explore search and global repository search match topic names.
- `GET /api/v1/search` supports `type=all|repositories|issues|users`, `q`, `limit`, and `offset`. Repository and issue/PR results include private repositories only when the authenticated actor has access; anonymous callers see public data only. Local user search matches username, display name, and bio.

### Browser sessions

- `GET /api/v1/user/sessions` lists unexpired sessions for the authenticated actor with `current` marking the caller's session. `last_seen_at` is refreshed at most once per minute.
- `DELETE /api/v1/user/sessions/{id}` revokes one session owned by the caller; `POST /api/v1/user/sessions/revoke-others` deletes all other sessions for the actor while keeping the current browser session. Cookie-authenticated mutations require CSRF protection.

### Admin user controls

- `PATCH /api/v1/admin/users/{username}` accepts `{"isAdmin": true|false}` and/or `{"disabled": true|false}`.
- Disabling sets `actors.deleted_at` (so login, sessions, passkeys, and API tokens are rejected), deletes all sessions, and revokes active API tokens. Re-enabling clears `deleted_at`; the user can log in and issue new tokens again.
- Safety guards: administrators cannot disable or demote themselves, and the last active local administrator cannot be disabled or demoted. Unknown users return 404. Every change is written to the audit log (`admin.user.update`).

### Pull request closing keywords

- On merge, the pull request title/body is scanned for `close`/`closes`/`closed`, `fix`/`fixes`/`fixed`, and `resolve`/`resolves`/`resolved` followed by `#N`. Matching open issues in the same repository are closed with `closed_at` and an audit entry (`issue.close`, reason `pull_request_merged`).


## 12. Commit Statuses, Required Checks, and Token Scopes

### Commit statuses

- `POST /api/v1/repos/{owner}/{repo}/commits/{sha}/statuses` requires repository write access and accepts `context` (1-100 chars), `state` (`pending|success|failure|error`), optional `description` (max 500) and optional http(s) `targetUrl` (max 1000). The commit must exist in the repository; short SHAs are resolved to the full SHA.
- Statuses are unique per `(repository_id, sha, context)`; posting again updates the existing row (latest state wins). `GET /api/v1/repos/{owner}/{repo}/commits/{sha}/status` returns `state` (`failure` if any failure/error, `pending` if any pending or no statuses, otherwise `success`), `statuses`, and `totalCount`. It is readable with repository read access.
- Pull request detail responses include `checks` (latest statuses for the PR head SHA) and `checksState`.
- Branch protection rules accept `requiredChecks` (up to 10 context names). Merging checks the current pinned head SHA: every required context must exist and be `success`; otherwise the merge returns `409 required_checks_pending` with the failing/missing context name. Required approvals remain enforced independently.

### Personal access token scopes and expiry

- `POST /api/v1/tokens` accepts `scopes` (`api`, `git`; omitted means both) and `expiresInDays` (`0` = never, max 3650). List responses include `scopes` and `expiresAt`.
- Bearer API authentication requires the `api` scope (`AuthenticateAPIToken`); Git HTTP Basic authentication requires `git` (`AuthenticateGit`). Tokens missing the required scope are treated as invalid credentials. Disabled users and expired/revoked tokens are rejected.

### ActivityPub / ForgeFed

ActivityPub and ForgeFed are conceptual references only. Nexora implements **NP/1 only** and does not expose an ActivityPub/ForgeFed bridge or accept ActivityPub inbox traffic.


## 13. Release Assets and Pull Request Comments

### Release assets

- Upload: `POST /api/v1/repos/{owner}/{repo}/releases/{id}/assets` as `multipart/form-data` with a `file` part (repository write permission required; maximum 100 MB; optional `name` form field overrides the filename). Filenames are restricted to a single path component; duplicate names within a release return `409`.
- Files are stored under `<data_dir>/release-assets/<release_id>/<asset_id>` with metadata in `release_assets`; deleting a release removes its asset directory.
- Download: `GET /api/v1/repos/{owner}/{repo}/releases/{id}/assets/{assetId}` streams the file with `Content-Disposition: attachment` and increments `download_count`. Assets of draft releases return `404` for anonymous/non-writer callers and are downloadable by repository writers. `DELETE` requires write permission and removes both the database row and file.
- Release responses include an `assets` array; `GET .../releases/{id}/assets` lists assets directly. Draft visibility rules match release reads.

### Pull request comments

- `GET/POST /api/v1/repos/{owner}/{repo}/pulls/{number}/comments` and `PATCH/DELETE .../pulls/{number}/comments/{id}` manage PR conversation comments. Any authenticated user with repository read access can create a comment; the author or a repository writer can edit/delete it.
- Comment payload: `body` (required), optional `path` and positive `line` (line comments require a path), optional `side` (`new` default, or `old`). Each comment records the PR head SHA at creation; `commitSha` is returned in responses.
- Comments appear in PR detail `comments` and the PR Conversation panel. Creation emits `pull_request.comment` notifications and webhook events, and is recorded in the audit log.

## 14. Protected Tags

- Repository admins manage protected tag patterns with `GET/PUT/DELETE /api/v1/repos/{owner}/{repo}/tag-protections` (`PUT` body `{"pattern":"release-*"}`, `DELETE` query `?pattern=...`). Patterns use the same shell-style wildcard syntax as branch protection.
- Patterns are mirrored to `<repo>.git/nexora-protected-tags`; the pre-receive hook rejects pushes that create/update/delete tags whose name matches any pattern. Removing the last pattern deletes the file.

## 15. Repository Archive

- Admins toggle `archived` through `PATCH /api/v1/repos/{owner}/{repo}` (`{"archived": true|false}`) or repository settings.
- Archiving writes `<repo>.git/nexora-archived`; the pre-receive hook rejects all Git pushes (HTTP and SSH). `AuthorizeWrite` and issue/PR/comment/review mutation paths also reject archived repositories with 403.
- Reads, cloning, releases, webhooks/stars/watch remain available. Unarchiving removes the marker and restores write access.

## 16. Pull Request Auto-Merge

- Authors or repository writers enable auto-merge with `POST /api/v1/repos/{owner}/{repo}/pulls/{number}/auto-merge` (`{"enabled":true,"method":"merge|squash|rebase"}`); disable with `{"enabled":false}`.
- Auto-merge is attempted immediately and again whenever a commit status is posted as `success` for the PR head SHA (`TryAutoMerge`). It respects draft state, branch protection approvals, and required checks; merge failures leave auto-merge enabled for a later trigger. Successful merges clear the flag.

## 17. CODEOWNERS

- On pull request merge the target instance reads `CODEOWNERS`, `.github/CODEOWNERS`, or `docs/CODEOWNERS` from the target branch and evaluates rules with last-match-wins semantics.
- Owners may be local usernames (`@alice`) or actor URIs (`https://instance.example/users/bob`). For every file changed in the PR that matches a rule, at least one listed owner must have submitted an `approved` review on the current PR head SHA.
- Missing owner approval blocks the merge with `409 code_owner_review_required` naming the file. Repositories without a CODEOWNERS file are unaffected.

## 18. Git LFS

- The Git Smart HTTP path `/{owner}/{repo}.git/info/lfs/...` exposes the Git LFS Batch API (`POST .../info/lfs/objects/batch`), object upload (`PUT .../objects/{oid}`), download (`GET .../objects/{oid}`), and verify (`POST .../objects/{oid}/verify`).
- Authentication uses existing Git credentials: HTTP Basic with a PAT carrying the `git` scope (or bearer/session auth). Upload requires write access; download requires read access. Private repositories reject anonymous requests.
- Objects are content-addressed by SHA-256 under `<data_dir>/lfs/objects/<aa>/<bb>/<oid>`; uploads are streamed to a temp file, verified against the OID, and atomically moved. Maximum object size is 2 GB; batch requests allow up to 100 objects.
- Batch responses use the `basic` transfer adapter with absolute action URLs and echo the caller's Authorization header so `git lfs` can upload/download follow-up requests.

### File locking

- `GET /{owner}/{repo}.git/info/lfs/locks` lists repository locks (`path`, `id`, `limit`, and opaque `cursor` query parameters; max 1000 per page). `POST .../info/lfs/locks` with `{"path":"..."}` creates a lock (write access required; duplicate paths return `409` with the existing lock). `POST .../info/lfs/locks/verify` splits locks into `ours` and `theirs` for the authenticated actor. `POST .../info/lfs/locks/{id}/unlock` removes a lock; only the lock owner or a repository admin using `{"force":true}` may unlock.
- Locking uses the existing Git credentials (PAT with `git` scope via Basic auth, or session/bearer auth). Reads require repository read access; writes require write access and reject archived repositories. Paths are repository-relative POSIX paths (no `..`, backslashes, or control characters).
- Locks are stored in `lfs_locks` keyed by `(repository_id, path)` and audited as `lfs.lock.create` / `lfs.lock.unlock`. Real `git lfs lock`, `git lfs locks`, and `git lfs unlock` commands work against these endpoints.

## 19. Cross-Repository Code Search

- `GET /api/v1/search/code?q=...&limit=...` searches tracked files in up to 25 accessible repositories (public repositories plus private repositories the authenticated actor can read) using literal `git grep` on each repository's default branch.
- Anonymous callers only search public repositories; authenticated callers include accessible private repositories. Each result includes repository owner/name/URI, default branch, path, line, matched text, and kind. Results are capped at the requested limit (default 50, max 200).
- The `/search` UI has a **Code** tab that links each hit to the corresponding blob view.

## 20. Merge Queue

- `POST /api/v1/repos/{owner}/{repo}/pulls/{number}/merge-queue` (`{"method":"merge|squash|rebase"}`) queues a PR; `DELETE` removes it; `GET /api/v1/repos/{owner}/{repo}/merge-queue` lists queued entries in FIFO order.
- The first queued PR is merged when branch protection, required checks, CODEOWNERS, and required reviewers are satisfied. A blocked head entry stops the queue so later PRs cannot jump ahead; closed PRs are marked removed automatically. Queue processing is triggered on enqueue and on successful commit status updates.
- Merges use the repository owner actor and the queued method; successful entries are marked `merged`. The PR detail page has Add/Leave merge queue controls alongside auto-merge.

## 21. Repository Lifecycle Federation Events

- Repository updates and deletions publish signed `repository.update` and `repository.delete` events to the repository's event targets: follower origins for public repositories and active grant origins for private repositories.
- Payload contains a repository snapshot (`id`, `uri`, `owner`, `name`, `description`, `visibility`, `defaultBranch`, `topics`, `archived`, `acceptRemoteContributions`) plus `updatedAt` (and `deletedAt` for delete). Events are queued in the standard outbox with retries/dead-letter and audited as inbox events on recipients.


## 22. Branch Management

- `POST /api/v1/repos/{owner}/{repo}/branches` accepts `{"name":"feature/x","from":"main"}` (repository write access required). `from` defaults to the default branch and may be any branch, tag, or commit revision. The branch name is validated with Git ref rules and the new ref is created with a compare-and-swap so an existing branch returns `409 branch_exists`.
- `DELETE /api/v1/repos/{owner}/{repo}/branches?name=feature%2Fx` deletes a branch (write access required). The default branch (`409 default_branch`), branches matching any branch-protection pattern (`409 branch_protected`), missing branches (`404`), and archived repositories are rejected.
- The repository Code tab shows **New branch** and **Delete branch** controls for writers. Both operations are audited (`branch.create`, `branch.delete`).

## 23. Label Management

- `PATCH /api/v1/repos/{owner}/{repo}/labels/{id}` updates `name`, `color` (6-digit hex, optional `#`), and/or `description`; `DELETE /api/v1/repos/{owner}/{repo}/labels/{id}` removes a label and its issue associations via cascade. Both require repository write access and reject archived repositories.
- Label validation matches creation rules (name 1-50 characters, description max 200 characters); duplicate names return `409`. Updates and deletes are audited (`label.update`, `label.delete`).
- Repository settings includes a Labels section to create, edit, and delete labels.


## 24. PR Lifecycle, Metadata, and Comment Federation

- `PATCH /api/v1/repos/{owner}/{repo}/pulls/{number}` edits title, body, and draft state (author or repository writer).
- `POST .../pulls/{number}/reopen` reopens a closed pull request (merged PRs cannot be reopened). Emits `pull_request.reopen`.
- `PATCH .../pulls/{number}/metadata` sets `labels`, `assignees`, and `milestone` (title/number or `null` to clear). Convenience endpoints: `POST/DELETE .../pulls/{number}/labels`, `POST/DELETE .../pulls/{number}/assignees`.
- `POST .../pulls/{number}/reviews/{reviewId}/dismiss` marks a review dismissed; dismissed reviews no longer count toward approvals.
- PR comments are federated as `pull_request.comment` events and deduplicated by `origin_event_id`.
- Issue comments support `PATCH/DELETE .../issues/{number}/comments/{id}` (author or repository writer).
- Issue templates support `PATCH .../issue-templates/{id}`; milestones support `PATCH/DELETE .../milestones/{number}`.

## 25. Repository Operations

- `PATCH /api/v1/repos/{owner}/{repo}` accepts `name` and `owner` (username or organization slug) for rename/transfer. Issue and PR URIs under the repository are rewritten in the same transaction. The Git storage directory is keyed by repository UUID and does not move.
- `GET /api/v1/repos/{owner}/{repo}/compare?base=...&head=...` returns merge base, commits, file stats, and patch.
- `GET /api/v1/repos/{owner}/{repo}/archive?format=zip|tar.gz&ref=...` downloads a snapshot archive.
- Commit detail responses include `signature` (`signed`, `verified`, `status`, `signer`). Verification uses `git verify-commit` when the signer key is available locally; otherwise the commit is reported as signed but unverified.
- `GET/POST/DELETE /api/v1/repos/{owner}/{repo}/lfs-locks` manage LFS locks from the web UI/session API (in addition to the Git LFS lock protocol).

## 26. Organizations, Notifications, and Account Deletion

- `PATCH /api/v1/orgs/{slug}` edits display name and bio (owner/admin); `DELETE /api/v1/orgs/{slug}` soft-deletes an organization that owns no repositories (owner only).
- Organization pages list private repositories to viewers with access (owner, organization member, or repository member).
- `GET/PUT /api/v1/notifications/preferences` stores per-user category preferences (`issues`, `pull_requests`, `reviews`, `mentions`, `email`); disabled categories are skipped during notification fan-out.
- `DELETE /api/v1/user` with `{"password":"..."}` soft-deletes the local account, revokes sessions and tokens, and refuses to delete the last active administrator.

## 27. Federation Events and Allowlist

- Additional event types: `pull_request.reopen`, `pull_request.comment`, `release.create`, `release.update`, `release.publish`, `release.delete`, `actor.create`, `actor.update`, `actor.delete`.
- `repository.create` is published when a repository is created; `actor.update` is published on profile changes.
- Remote actors with write access may merge pull requests via the `pull_request.merge` activity.
- `GET/POST/DELETE /api/v1/admin/instance-allowlist` manages an optional allowlist. When non-empty, inbox requests from origins not on the list are rejected with `403 instance_not_allowlisted`.

## 28. Observability and Discovery

- `GET /metrics` exposes Prometheus text metrics (users, repositories, issues, open PRs, federation delivery/inbox counters).
- `GET /api/v1/openapi.json` serves an OpenAPI 3.0 document describing the main endpoints.
- `GET /sitemap.xml` lists public repositories; `GET /robots.txt` disallows API/admin/settings/federation paths.


## 29. Filters, Wiki History, Snippets, and Instance Settings

- Issue and PR listings accept `state`, `label` (name or ID), `assignee` (username or actor URI), `author`, `milestone` (title or number), and `q` (title/body substring) query parameters. The Issues and Pull requests pages expose matching filter controls.
- Wiki pages record a revision on every save. `GET .../wiki/{slug}/revisions` lists revisions, `GET .../wiki-revisions/{revisionId}` returns one, and `GET .../wiki-search?q=...` searches titles, bodies, and slugs.
- Snippets support comments (`GET/POST .../snippets/{id}/comments`, `DELETE .../comments/{commentId}`), revision history (`GET .../snippets/{id}/revisions`), and forking (`POST .../snippets/{id}/fork`).
- `GET/PATCH /api/v1/admin/settings` reads and updates `instanceName` and `registrationEnabled`. Overrides are stored in `instance_settings`, applied at startup, and take effect immediately (registration policy is enforced by the auth service).
- Email notification delivery respects the per-user `email` notification preference.
- Commit signature inspection now reads `git verify-commit` diagnostics from stderr and recognizes both GPG and SSH signatures.


## 30. Additional Endpoints and UI

- `GET .../issues/{number}/comments` lists issue comments; `GET .../pulls/{number}/reviews` lists PR reviews.
- `GET .../wiki/{slug}/revisions/{revisionId}/diff` returns a line-based diff against the previous revision.
- `PATCH .../snippets/{id}/comments/{commentId}` edits a snippet comment (author or admin).
- User profiles (`GET /api/v1/users/{username}`) include private repositories the viewer can access.
- `actor.create` is emitted on registration and `actor.delete` on account deletion; `issue.create` activities accept optional `labels`, `assignees`, and `milestone` fields.
- Issue templates and milestones can be edited/deleted from repository settings; the Pull requests page shows the merge queue; Issues, Pull requests, and Notifications support "Load more" pagination.
