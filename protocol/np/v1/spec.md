# Nexora Protocol (NP/1) Specification

- Status: Draft, implementation target for Nexora Phase 0-3
- Version: `np/1`
- Editors: The Nexora Authors
- License: AGPL-3.0-or-later (repository license; a separate specification license may be adopted before public release)

## 1. Scope and Design Goals

NP/1 is a minimal federation protocol for Git forges. It lets independently operated instances:

- discover each other's actors and public repositories;
- exchange repository metadata, issues, comments, pull requests, and reviews;
- verify the authenticity of requests and the authority of the sending instance;
- restrict private repository data to explicitly authorized instances; and
- preserve pull request state and Git objects when a source repository is remote, private, or deleted.

The normative keywords MUST, MUST NOT, REQUIRED, SHOULD, SHOULD NOT, and MAY are used as in RFC 2119.

Design principles:

1. **Independence** — each instance controls its own users, repositories, policies, and data.
2. **Federation without shared administration** — federation is interoperability, not delegation of administrative authority.
3. **User sovereignty** — an actor's home instance is authoritative for its profile and keys.
4. **Repository ownership** — the repository-owning instance is authoritative for the repository and its issues, pull requests, and reviews.
5. **Minimalism** — HTTPS, JSON, Ed25519 signatures, WebFinger/well-known discovery, and an inbox/outbox model. No JSON-LD, DHT, or peer-to-peer gossip transport is required.
6. **Extensibility** — unknown event types and payload fields are ignored; protocol versions are explicit.

NP/1 is not wire-compatible with ActivityPub or ForgeFed. It borrows actor/inbox/outbox and forge-object concepts as design references only; Nexora implements NP/1 only and does not provide an ActivityPub or ForgeFed bridge.

## 2. Conventions

- **Origin**: an `https://host[:port]` origin with no trailing slash. Production origins MUST use HTTPS. HTTP is permitted only in local development and tests.
- **URI**: an absolute URI identifying an actor, repository, issue, pull request, or event.
- **Instance**: one deployment of a Nexora-compatible server identified by its origin.
- **Home instance**: the instance whose origin appears in an actor URI.
- **Owning instance**: the instance whose origin appears in a repository, issue, or pull request URI.
- Timestamps are RFC 3339 UTC strings with a `Z` suffix.
- Binary values are standard base64 unless a field is explicitly named with a URL-safe variant.
- Identifiers are UUIDv7 in storage. Public URIs and event IDs are opaque strings and MUST NOT be parsed for database keys.

## 3. Identity and Addressing

### 3.1 Actors

An actor is displayed as `username@domain`, for example `alice@forge.example`.

- Actor URI: `https://forge.example/users/alice`
- Actor key ID: `https://forge.example/users/alice#key-1`

Usernames:

- MUST match `^[a-z0-9][a-z0-9-]{1,38}$` after normalization.
- MUST be reserved against route words: `admin`, `api`, `explore`, `federation`, `login`, `logout`, `nodeinfo`, `register`, `settings`, `users`, `assets`, `static`, `well-known`, and any other instance-configured reserved name.
- MUST be immutable in `np/1`. A rename requires a future protocol mechanism and MUST NOT silently change an actor URI.

Actor documents MUST NOT expose passwords, session tokens, private keys, email addresses, or other private data.

### 3.2 Repositories

- Repository URI: `https://forge.example/alice/project`
- Git clone URL: `https://forge.example/alice/project.git`
- Issue URI: `https://forge.example/alice/project/issues/12`
- Pull request URI: `https://forge.example/alice/project/pulls/7`

Repository names are canonical lowercase slugs using `[a-z0-9._-]`, MUST not be `.` or `..`, and MUST be unique within an owner. The owning instance is authoritative for repository metadata and access control.

A local repository's owner MUST be a local actor. A fork is a separate repository whose document may include `forkedFrom` pointing to another repository URI; it is not a shared Git object store in `np/1`.

### 3.3 Events

Event IDs are absolute URIs under the emitting instance:

```text
https://forge.example/federation/v1/events/{uuid}
```

Event IDs MUST be globally unique for the lifetime of the emitting instance. An event body is immutable. Retries of the same delivery MUST reuse the same event ID and body bytes.

## 4. Discovery

### 4.1 Instance document

`GET /.well-known/nexora` returns `application/nexora+json` (or `application/json` with the same body):

```json
{
  "protocol": "np/1",
  "software": "nexora",
  "version": "0.1.0",
  "instance": {
    "origin": "https://forge.example",
    "name": "Forge Example",
    "keyId": "https://forge.example/federation/v1/keys/instance#key-1",
    "publicKey": {
      "algorithm": "ed25519",
      "publicKey": "BASE64_RAW_32_BYTES"
    }
  },
  "endpoints": {
    "inbox": "https://forge.example/federation/v1/inbox",
    "events": "https://forge.example/federation/v1/events/{id}",
    "gitCapabilities": "https://forge.example/federation/v1/git/bundles"
  },
  "limits": {
    "maxBodyBytes": 1048576,
    "privateCacheTtlSeconds": 86400
  }
}
```

The document MUST NOT include private repository counts, user directories, or other private metadata. It MAY include aggregate public statistics.

### 4.2 WebFinger

`GET /.well-known/webfinger?resource=acct:alice@forge.example` returns a JRD:

```json
{
  "subject": "acct:alice@forge.example",
  "links": [
    {
      "rel": "self",
      "type": "application/nexora+json",
      "href": "https://forge.example/users/alice"
    }
  ]
}
```

Unknown actors MUST return 404.

### 4.3 NodeInfo

`GET /.well-known/nodeinfo` and a NodeInfo 2.1 document provide standard software discovery. They are informative for clients and MUST NOT be used as an authorization source.

### 4.4 Resource documents

- `GET /users/{username}` returns an Actor document when `Accept` includes `application/nexora+json`, otherwise the HTML profile page.
- `GET /{owner}/{repository}` returns a Repository document when `Accept` includes `application/nexora+json`, otherwise the HTML repository page.
- Public resources MAY be fetched without a signature.
- Private repositories MUST return 404 to any request that is not an authenticated, signed federation request from an authorized instance. They MUST NOT appear in search, Explore, sitemaps, public APIs, or instance statistics.
- Exception for Git Smart HTTP: because Git clients send credentials embedded in a URL only after receiving an authentication challenge, a private repository's Git endpoints MAY return `401 Unauthorized` with `WWW-Authenticate: Basic realm="Nexora"` to unauthenticated requests. After credentials are supplied, unauthorized requests MUST NOT disclose content. Non-Git API and federation endpoints keep the 404 rule.

## 5. Authentication and Signatures

Authenticity and authorization are separate steps. A valid signature proves who sent a message; it does not grant permission to perform the operation.

### 5.1 Keys

- **Instance key**: Ed25519. Published in `/.well-known/nexora`. Used to sign HTTP requests. Key ID is `https://{instance}/federation/v1/keys/instance#{key-number}`.
- **Actor key**: Ed25519. Published in the Actor document's `publicKeys` array. Used by the actor's home instance to sign actor-originated activity bodies. Key ID is `https://{home}/users/{username}#key-{n}`.
- Private keys are stored encrypted at rest by their instance. Public keys are raw 32-byte Ed25519 keys encoded in standard base64.
- A key ID's origin MUST match the origin of the instance or actor that owns it. A key ID from another origin MUST be rejected.
- Key rotation adds a new key ID. Historical keys remain valid for verification of previously signed objects for a configured retention window; revocation is propagated to peers.

### 5.2 HTTP request signature

Federation requests use RFC 9421 HTTP Message Signatures with an Ed25519 instance key. The signature label is `sig1`.

Signed components:

```text
("@method" "@target-uri" "@authority" "content-digest" "date" "nexora-nonce")
```

For requests without a body, `content-digest` MAY be omitted. The exact component list used is carried in `Signature-Input`.

Required headers:

- `Date` — IMF-fixdate.
- `Nexora-Nonce` — at least 128 bits of fresh randomness, base64url encoded.
- `Content-Digest` — RFC 9530 digest (`sha-256=:BASE64:`) for every request with a body.
- `Signature-Input` — RFC 9421 parameters including `created`, `expires`, `keyid`, and `alg="ed25519"`.
- `Signature` — RFC 9421 signature value `sig1=:BASE64:`.

Verification steps on the recipient:

1. Reject missing or malformed headers, non-HTTPS transport in production, or bodies exceeding the configured limit.
2. Reconstruct the RFC 9421 signature base from the actual request method, absolute target URI, authority, headers, and `Signature-Input`.
3. Resolve the instance public key from the key cache or `/.well-known/nexora` of the key ID's origin, using an SSRF-safe fetcher.
4. Verify the Ed25519 signature.
5. Reject if `created`/`expires` or `Date` are outside a ±300-second window, or if `expires` is unreasonably far in the future.
6. Reject if `(key origin, nonce)` was already used; store the nonce until its expiry plus the clock-skew window.
7. Apply instance block/allow policy before parsing or processing the body.

### 5.3 Actor signature

Every envelope with `kind: "activity"` MUST include:

```http
Nexora-Actor-Signature: keyid="https://a.example/users/alice#key-1",alg="ed25519",signature="BASE64"
```

The signature is Ed25519 over the UTF-8 bytes of:

```text
"nexora-activity-v1\n" + <exact Content-Digest header value>
```

The recipient verifies it with the actor's public key after verifying the HTTP instance signature. The actor key ID's origin MUST equal the origin of `actor` and, for activities, the origin of `origin`. The actor signature MUST be verified over the exact received body bytes; parsing and re-serialization MUST NOT be used to compute the digest.

For `kind: "event"`, an actor signature is not required because the authoritative owning instance emits and signs the event. The event's `actor` is the attributed actor and MAY belong to a different origin from `origin`. Recipients MUST verify that `origin` is authoritative for the event's object according to Section 6.

## 6. Authority and Event Model

### 6.1 Authority matrix

| Object / action | Authoritative instance | Notes |
|---|---|---|
| Actor profile and keys | Actor's home instance | Remote instances cache a read-only copy |
| Repository metadata, visibility, ACL, grants | Repository-owning instance | Remote instances never administer it |
| Issue, issue comments, labels, assignees, state | Repository-owning instance | Remote actors act through activities |
| Pull request, reviews, merge state | Target repository-owning instance | Source instance proposes changes |
| Source repository refs and commits | Source repository-owning instance | Target pins required commits |
| Instance block list and instance keys | Each instance for itself | Never delegated to a peer |

Remote actors can receive `read` or `write` grants. `owner` and `admin` are reserved for local actors. A remote event MUST NOT change local ownership, admin membership, instance blocks, or local instance configuration.

### 6.2 Envelope

```json
{
  "id": "https://a.example/federation/v1/events/0195f0f3-7c1e-7b2a-9d3e-1a2b3c4d5e6f",
  "version": "np/1",
  "kind": "activity",
  "type": "issue.comment",
  "actor": "https://a.example/users/alice",
  "origin": "https://a.example",
  "object": "https://b.example/bob/project/issues/12",
  "published": "2026-12-19T00:00:00Z",
  "visibility": "public",
  "to": ["https://b.example"],
  "causationId": null,
  "payload": {
    "body": "Looks good to me."
  }
}
```

Rules:

- `id` is a globally unique event URI.
- `version` is `np/1`.
- `kind` is `activity` (an intent sent to the authoritative instance) or `event` (an authoritative state record emitted by the owning instance).
- `actor` is the attributed actor URI.
- `origin` is the emitting instance origin.
- For `kind: "activity"`, `origin` MUST equal the origin of `actor`.
- For `kind: "event"`, `origin` MUST be authoritative for `object` (see Section 6.1) and MUST NOT be assumed to equal the actor's origin.
- `object` is the target resource URI. For creation activities/events, it identifies the containing repository or issue; the created resource URI appears in the payload or event after creation.
- `visibility` is `public` or `private`.
- `to` is an array of recipient instance origins. For private events it MUST list only authorized origins. For public events it MAY list known participants plus instances that followed the repository via `repository.follow`; public objects remain fetchable on demand. `repository.unfollow` stops future follower delivery. Follow relationships do not grant write or administrative authority.
- `published` is the emitter's timestamp in UTC.
- `causationId` optionally references the activity event ID that caused an authoritative event.
- `payload` is an event-type-specific JSON object. Unknown fields MUST be ignored.

### 6.3 Delivery

Delivery is asynchronous:

1. A local action or accepted activity creates an authoritative event.
2. The event is persisted atomically with one or more delivery records in `outbox_events`/`deliveries`.
3. A worker delivers `POST` requests to the recipient's `endpoints.inbox`, signing with the emitting instance key.
4. The recipient verifies the HTTP signature, content digest, nonce, and timestamp before accepting the body.
5. The recipient stores the event by unique `id` and processes it idempotently.
6. A `2xx` response acknowledges durable acceptance. Non-2xx responses and network errors are retried with exponential backoff and jitter up to a configured limit, then moved to a dead-letter state for operator inspection.

The recipient MUST return `202 Accepted` for a newly accepted asynchronous event and MAY return `200 OK` for an already-processed duplicate. Duplicate events MUST NOT repeat side effects.

### 6.4 Event types

| Type | Allowed kinds | Object | Payload summary |
|---|---|---|---|
| `actor.create` | event | Actor URI | Actor document snapshot |
| `actor.update` | event | Actor URI | Changed actor profile fields; keys use `publicKeys` |
| `actor.delete` | event | Actor URI | `{ "deletedAt": "..." }` |
| `repository.create` | event | Repository URI | Repository document snapshot |
| `repository.update` | event | Repository URI | Changed repository metadata |
| `repository.delete` | event | Repository URI | `{ "deletedAt": "..." }` |
| `repository.grant` | event | Repository URI | `{ "actor": "URI", "role": "read\|write", "expiresAt": null }` |
| `repository.revoke` | event | Repository URI | `{ "actor": "URI", "reason": "..." }` |
| `repository.revoke.ack` | event | Repository URI | `{ "actor": "URI", "purgedAt": "..." }` |
| `repository.follow` / `repository.unfollow` | activity | Repository URI | `{}`; registers or removes follower instance delivery for public repository events |
| `issue.create` | activity, event | Activity: Repository URI. Event: Issue URI | `title`, `body`, `labels?`, `assignees?`, `author` |
| `issue.update` | activity, event | Issue URI | `title?`, `body?`, `labels?` (label names or IDs, replaces the set), `assignees?` (actor URIs or local usernames, replaces the set), `milestone?` (title, number, or `null` to clear) |
| `issue.close` / `issue.reopen` | activity, event | Issue URI | optional `reason` |
| `issue.comment` | activity, event | Issue URI | `body`, `comment` snapshot on event |
| `issue.delete` | activity, event | Issue URI | optional `reason`; soft-deletes the issue and removes it from normal listings |
| `pull_request.create` | activity, event | Activity: target Repository URI. Event: PR URI | `title`, `body`, `sourceRepository`, `sourceRef`, `targetRef`, `headSha`, `baseSha`, `headRepository?` |
| `pull_request.update` | activity, event | PR URI | `title?`, `body?`, `headSha?`, `baseSha?` |
| `pull_request.review` | activity, event | PR URI | `state`: `approved\|changes_requested\|commented`, `body?`, `commitSha` |
| `pull_request.merge` | activity, event | PR URI | `mergeCommitSha`, `mergedBy`, `mergedAt` |
| `pull_request.close` | activity, event | PR URI | optional `reason` |

Event types not listed here are extension events. Receivers MUST ignore unknown types and MUST NOT treat them as authorization to mutate local state.

For `issue.update`, the repository-owning instance authorizes the remote actor as the issue author or as a repository writer (for private repositories this means an active `write` grant). Label references that do not resolve to a label in the repository are rejected without mutating the issue. Assignee references must resolve to a known local actor or a cached remote actor URI; milestone references resolve by title or milestone number.

### 6.5 Inbox processing order

For every inbox request:

1. Enforce transport and body limits; parse only after signature verification where practical.
2. Verify the instance HTTP signature, timestamp, nonce, and digest.
3. Reject if the sending instance is blocked.
4. Parse the envelope and check `version`, required fields, and that `origin` matches the signing instance.
5. For `activity`, verify `Nexora-Actor-Signature` and actor-origin binding.
6. Resolve the target object locally. A remote instance MUST NOT create shadow copies of objects it does not own.
7. Authorize the actor against local ownership and ACLs.
8. Deduplicate by event ID, store, and process in a transaction. Emit any resulting authoritative event through the outbox.
9. Apply private-event retention metadata when `visibility` is `private`.

## 7. Access Control

### 7.1 Visibility

- `public`: anonymous read is allowed. Public repository metadata, issues, PRs, and Git fetch are available subject to instance policy. Public repositories MAY accept remote issue/PR interactions from non-blocked instances; the owning instance may disable remote contributions per repository.
- `private`: authentication and an active grant are required for every operation, including Git fetch, issue/PR read, and federation fetch. Unauthorized responses MUST NOT reveal whether the resource exists.

### 7.2 Roles

| Role | Read | Write | Admin |
|---|---|---|---|
| read | yes | no | no |
| write | yes | yes | no |
| admin | yes | yes | yes |
| owner (local actor) | yes | yes | yes |

- Remote actors may receive `read` or `write` only.
- Admin actions include repository settings, visibility changes, member management, grant management, deletion, and instance blocking UI.
- Public repositories allow authenticated users with read access to open issues, comment, and propose PRs. Private repositories require an explicit grant.
- Merge requires `write` or higher on the target repository.

### 7.3 Grants

`repository_grants` records a local decision by the owning instance. A grant:

- names the remote actor URI and role (`read` or `write`);
- is created, changed, or revoked only by a local owner/admin;
- is delivered to the remote actor's home instance as `repository.grant` or `repository.revoke`;
- does not grant administrative authority or ownership.

## 8. Private Federation

Private repository information MUST NOT be delivered using the same path as public events.

### 8.1 Discovery and metadata

- Private repositories MUST be absent from Explore, search, public APIs, sitemaps, instance statistics, and public actor/repository listings.
- A private repository document MUST NOT be fetchable without a signed request from an authorized instance. The response to an unauthorized request is 404.
- Public events about a private repository MUST NOT exist. Events for private repositories MUST have `visibility: "private"`.

### 8.2 Delivery and audience

- A private event's `to` list is computed from active grants and MUST contain only origins that host currently authorized actors or that are required participants in the object's history.
- A receiving instance MUST NOT forward a private event to any other instance.
- Receiving instances MUST enforce local access against their own grant state; access to the event cache MUST be limited to local actors with an active grant for that repository or a legitimate participant role.
- Private events are transported over HTTPS. Implementations MUST NOT place them in public caches, public outboxes, or unauthenticated endpoints.

### 8.3 Retention and revocation

- A receiving instance caches private events for at most the TTL declared by the sender, default 24 hours and capped by local policy. Expired entries are purged, including any raw bodies and derived summaries.
- Authoritative private objects remain on the owning instance in accordance with its own retention policy.
- On grant revocation the owning instance immediately stops new deliveries, invalidates private Git capabilities, and sends `repository.revoke` to the affected instance.
- The receiving instance MUST revoke local access, purge cached private events and derived objects that are no longer needed, and respond with `repository.revoke.ack` within its configured purge window (default 1 hour). The owning instance records the acknowledgement and retries until received.
- `repository.revoke.ack` is emitted by the acknowledging instance, not the repository owner: its `origin` is the acknowledging instance, `object` is the repository URI, and `to` addresses the owning instance. Receivers MUST only accept acks from instances to which they sent a corresponding revocation.
- Immutable copies already cloned or exported cannot be recalled. Implementations MUST document this limitation and MUST NOT promise retroactive deletion of client-side copies.

### 8.4 Private Git capabilities

Fetching a private repository from another instance requires a short-lived capability issued by the owning instance:

- scoped to one repository, one or more refs or commit SHAs, one purpose (for example `pr.fetch`), and one recipient instance;
- expires quickly (default 15 minutes, maximum 1 hour);
- is delivered over a signed federation request or HTTPS response and is never exposed in public UI or logs;
- is bound to the recipient instance identity, and is invalidated when the grant is revoked;
- is exchanged over HTTPS with a signed request from the recipient instance.

The reference implementation issues a `pr.fetch` capability for a private source repository when its local owner proposes a `pull_request.create` activity. The capability is bound to the pinned commit and the target instance, and adds a private outgoing ref under `refs/nexora/out/*`. The target instance downloads a Git bundle from `GET /federation/v1/git/bundles` using the bearer capability plus its own signed GET request, then fetches the bundle into its hidden PR ref. This makes the fetched object set exactly the pinned commit history. Implementations MAY also expose equivalent Git Smart HTTP capabilities, provided the same scope, expiry, revocation, and recipient-binding rules apply.

Capabilities MUST NOT be reusable as general user tokens.

### 8.5 Cross-visibility changes

- Changing a repository from private to public publishes its current metadata and history. The UI MUST require an explicit confirmation.
- A PR from a private source repository to a public target repository publishes the commits shown in the PR diff. Creating such a PR MUST require explicit confirmation from the PR author. Merging publishes those commits permanently in the target history.
- A PR from a public source to a private target remains private according to the target repository.

## 9. Pull Requests and Git Objects

### 9.1 Unified PR model

A PR always records:

- target repository URI and target ref;
- source repository URI and source ref;
- pinned `baseSha` and `headSha` (full 40-character commit IDs);
- author actor URI;
- state: `open`, `closed`, or `merged`;
- draft flag on open PRs; draft PRs remain `open` but MUST NOT be merged until explicitly marked ready (which emits `pull_request.update`);
- merge method and merge commit SHA when merged.

Direct-branch PRs have `sourceRepository == targetRepository`. Fork-based PRs have a different source repository. Both use the same lifecycle.

### 9.2 Authority and commit acquisition

- The target repository's owning instance is authoritative for PR state, reviews, and merging.
- The source instance supplies commits. For a public source, the target may fetch from the public Git endpoint. For a private source, it obtains a capability as described in Section 8.4.
- The target MUST verify that `headSha` is reachable from the advertised source ref and that `baseSha` is an ancestor in the target repository when required by the creation request. It MUST NOT trust a SHA supplied only as text without the corresponding Git object.
- On creation and update, the target writes:
  - `refs/nexora/pr/<pr-id>/base` → pinned `baseSha`
  - `refs/nexora/pr/<pr-id>/head` → pinned `headSha`
- These refs are internal. Servers MUST hide them from Git advertisements and reject client pushes to `refs/nexora/*` with a pre-receive/update hook.

### 9.3 Survival after source changes

- Once pinned, the PR diff, commit list, reviews, and state remain available even if the source repository is deleted, renamed, or made private.
- An update to a PR requires a new signed activity/event with the new `headSha`. The target does not silently follow a moving branch on another instance. On `pull_request.update`, the target fetches the new head (public source or capability bundle), verifies it descends from the currently pinned head, moves `refs/nexora/pr/<id>/head` with an optimistic old-value check, refreshes the recorded commit list, and emits `pull_request.update`. Rewriting pinned history (a non-descendant head) MUST be rejected.
- When a PR is closed without merging, the target retains pinned objects for a configurable grace period (default 30 days) and then may purge unreferenced objects. When merged, the commits become part of target history and are not purged.
- If the source requests takedown, the target closes the PR, redacts the diff metadata if legally required, and deletes pinned objects that are not reachable from retained target history. The PR URI and minimal audit record may remain.

### 9.4 Reviews and merge

- Reviews are tied to a reviewer actor and the `commitSha` reviewed. States are `approved`, `changes_requested`, and `commented`.
- Approvals are advisory unless a future branch-protection policy requires them.
- Merging is performed only by the target instance and requires `write` or higher on the target repository. Draft PRs MUST be refused until marked ready.
- Supported merge methods are `merge` (default), `squash`, and `rebase`. All must verify the target branch's current tip, refuse conflicts, and update the target ref with an optimistic old-value check:
  - `merge` creates a merge commit with the target tip and pinned head as parents.
  - `squash` applies the PR changes as a single commit on the target tip.
  - `rebase` replays the PR commits onto the target tip and fast-forwards the target ref without an extra merge commit.
- All strategies preserve the pinned-commit rules; the PR records its merge method and resulting merge commit SHA (the squashed or final rebased commit for non-merge strategies).

## 10. HTTP Interface Summary

| Method | Path | Purpose |
|---|---|---|
| GET | `/.well-known/nexora` | Instance discovery and instance key |
| GET | `/.well-known/webfinger` | Resolve `acct:user@host` |
| GET | `/.well-known/nodeinfo` | NodeInfo discovery |
| GET | `/nodeinfo/2.1` | NodeInfo document |
| GET | `/users/{username}` | Actor document with NP media type |
| GET | `/{owner}/{repo}` | Repository document with NP media type |
| POST | `/federation/v1/inbox` | Receive signed activities/events |
| GET | `/federation/v1/events/{id}` | Fetch a public event record (optional; private events require auth) |
| GET | `/federation/v1/git/bundles` | Download a capability-scoped Git bundle (bearer capability + signed GET) |
| GET | `/federation/v1/keys/instance` | Instance key document (optional if in discovery) |

HTML pages and Git Smart HTTP endpoints share the URL space with resource documents; content negotiation selects JSON when `Accept: application/nexora+json` is present.

## 11. Error Handling

Errors use JSON:

```json
{
  "error": {
    "code": "forbidden",
    "message": "You do not have permission to perform this action."
  }
}
```

Recommended statuses:

- `400` malformed envelope or invalid signature input
- `401` missing/invalid signature or authentication
- `403` authenticated but not authorized (only when existence may be disclosed)
- `404` unknown or unauthorized private resource
- `409` duplicate conflict or PR merge conflict
- `413` body too large
- `422` schema/semantic validation failure
- `429` rate limited
- `500` internal error

A recipient MUST NOT reveal private repository existence through error differences.

## 12. Security Considerations

- **SSRF**: remote fetches MUST use HTTPS, resolve and validate destination addresses, reject loopback/private/link-local/metadata ranges, revalidate on redirects, cap redirects, response size, and timeouts, and avoid forwarding internal Authorization headers. Test configurations MAY explicitly allow loopback.
- **Replay**: timestamp windows plus origin-scoped nonce storage; event ID deduplication is separate and persists indefinitely for retained events.
- **Signature confusion**: key ID origin MUST match the signing origin; actor key origin MUST match the actor origin; never accept an arbitrary key URL supplied by the requester without origin validation.
- **Authorization**: local ACLs are checked after authenticity. Signed remote requests never alter local admin roles, ownership, or instance policy.
- **Content**: sanitize Markdown and HTML, set Content-Security-Policy, and treat remote display names, avatars, and links as untrusted.
- **Resource exhaustion**: limits on body size, event size, Git pack size, delivery concurrency, redirects, decompression, and per-instance/per-actor rate limits.
- **Private data**: redact private repository names and existence from logs exposed to other tenants; encrypt private keys and session secrets at rest; purge expired private caches.
- **Audit**: record grant changes, revocations, blocks, key rotations, merges, administrative actions, and delivery dead-letters.

## 13. Versioning and Extensibility

- `np/1` is carried in the discovery document and every event envelope.
- Adding optional fields or event types is backward compatible; receivers ignore unknown fields and types.
- Removing or reinterpreting a field requires `np/2` or a new versioned endpoint.
- JSON Schemas in `schema/` describe the envelope and core documents. They are normative for field names and types, while this document is normative for semantics, authority, and security.
- Conformance vectors in `test-vectors/` illustrate valid envelopes and signature inputs. Implementations SHOULD include equivalent tests.

## 14. References

- [ActivityPub (W3C Recommendation)](https://www.w3.org/TR/activitypub/)
- [ForgeFed](https://forgefed.org/)
- [Radicle](https://radicle.dev/)
- [RFC 9421: HTTP Message Signatures](https://www.rfc-editor.org/rfc/rfc9421)
- [RFC 9530: Digest Fields](https://www.rfc-editor.org/rfc/rfc9530)
- [RFC 8785: JSON Canonicalization Scheme](https://www.rfc-editor.org/rfc/rfc8785) (not required for `np/1` body signing, which signs exact body bytes)
