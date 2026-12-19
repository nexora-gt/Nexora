# ADR 0001: NP/1 authority, private federation, and PR Git object handling

- Status: Accepted
- Date: 2026-12-19

## Context

Nexora must federate development activity without sharing administrative control. The three areas most expensive to change later are:

1. Which instance is authoritative for which object and event.
2. How private repository data is delivered, cached, and revoked across instances.
3. How a pull request's Git objects are obtained and retained when the source repository is remote, private, or later deleted.

The protocol has to remain implementable by independent servers. ActivityPub, ForgeFed, and Radicle were reviewed:

- ActivityPub contributes actor/inbox/outbox concepts, WebFinger discovery, and signed HTTP delivery, but does not define Git forge semantics and normally uses JSON-LD.
- ForgeFed contributes repository, issue, and pull-request federation semantics, but is still evolving and is JSON-LD based.
- Radicle contributes content-addressed Git storage, cryptographic identity, signed collaboration records, and selective replication, but its peer-to-peer transport and gossip model is heavier than Nexora's MVP target.

## Decision

Nexora defines **NP/1**, a minimal JSON-over-HTTPS protocol that is not wire-compatible with ActivityPub or ForgeFed.

### Authority

- The home instance of an actor is authoritative for that actor's profile and keys.
- The repository-owning instance is authoritative for repository metadata, issues, issue comments, pull requests, and reviews.
- For a pull request, the target repository's owning instance is authoritative for PR state and merging. The source instance only proposes changes and supplies commits.
- Remote actions are submitted as signed `kind: "activity"` messages. The owning instance validates local permissions and emits a `kind: "event"` message as the authoritative record.
- Remote actors may hold `read` or `write` grants only. Ownership and `admin` are always local. Federation never transfers administrative authority.

### Signatures and authorization

- Each instance has an Ed25519 key that signs HTTP requests using RFC 9421 HTTP Message Signatures.
- Each actor has an Ed25519 key that signs the body digest of actor-originated activities.
- Authenticity is verified independently from local authorization: signature and replay checks first, then local ACL and instance-block checks.
- Event IDs are globally unique and deduplicated. Nonces and timestamps prevent replay.

### Private federation

- Private objects are excluded from discovery, search, Explore, public APIs, and public outboxes.
- Private events carry an explicit `to` list of recipient instance origins derived from active `repository_grants`. They must not be broadcast or re-federated.
- Grants are created and revoked only by local owners/admins.
- Remote private-event caches have a bounded TTL and are purged on revocation. A revocation acknowledgement is recorded.
- Private Git fetches use short-lived capabilities scoped to a repository, ref/commit, purpose, and recipient instance.
- The specification explicitly states the unavoidable limit: data already cloned cannot be recalled, and merging commits from a private source into a public target publishes those commits.

### PR Git objects

- PRs use one model for direct-branch and fork-based proposals, pinning `base_sha`, `head_sha`, source repository URI, source ref, and target ref.
- The target instance stores pinned commits under `refs/nexora/pr/<id>/base` and `refs/nexora/pr/<id>/head`.
- These refs are hidden from Git clients using `uploadpack.hideRefs`/`receivepack.hideRefs` and protected from client updates by a pre-receive hook.
- A PR remains readable after the source repository is deleted or made private.
- Merging is performed by the target instance using Git plumbing (`merge-tree --write-tree`, `commit-tree`, `update-ref`) with an optimistic old-value check. Merge Commit is the only MVP strategy. Conflicts are rejected for manual resolution.

## Consequences

- The schema includes grants, audience, private retention, pinned PR refs, and federation queues from Phase 1 even though private federation is implemented in Phase 3.
- Hidden PR refs must be configured on every bare repository and protected in hooks.
- Remote instances are trusted for authenticity of their own actors, but never for authorization over local objects.
- Private federated data has an explicit lifecycle and an acknowledgement for deletion; the spec documents the limits of revocation.
- ActivityPub and ForgeFed are design references only; Nexora implements NP/1 and does not provide a bridge to them.
