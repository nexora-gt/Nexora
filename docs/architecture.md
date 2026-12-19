# Nexora Architecture

This document describes the implementation structure. The normative federation rules are in [`protocol/np/v1/spec.md`](../protocol/np/v1/spec.md).

## Request Paths

- **Web UI**: React SPA served from the Go binary's embedded assets. Browser routes use the URL layout in the plan.
- **REST API**: `/api/v1/...`, JSON, authenticated by session cookie + CSRF token or a Bearer Personal Access Token.
- **Git Smart HTTP**: `/{owner}/{repo}.git/...`, authenticated and authorized by Go before delegating to `git http-backend`.
- **Federation**: `/.well-known/...`, `/users/{username}` (with `Accept: application/nexora+json`), repository URIs (NP representation), and `/federation/v1/...`.

## Core Services

- **identity**: actor URIs, usernames, UUIDv7 identifiers, Ed25519 key generation and storage.
- **auth**: Argon2id passwords, sessions, CSRF tokens, Personal Access Tokens.
- **permission**: repository roles (`read`, `write`, `admin`) and local/remote restrictions.
- **repository**: repository metadata, visibility, membership, and bare repository paths.
- **git**: Git CLI wrapper, Smart HTTP bridge, read APIs, pinned PR refs, merge plumbing.
- **issue**: issue numbers, comments, labels, and assignees.
- **pullrequest**: PR state, reviews, commit pinning, and merge orchestration.
- **federation**: NP/1 signatures, discovery documents, event envelopes, outbox/inbox workers, and SSRF-safe fetching.

## Storage

- PostgreSQL stores all metadata, permissions, audit logs, and federation queues.
- Bare Git repositories live under `<data_dir>/repos/<repository-uuid>.git`.
- Public schema migrations are embedded in the binary from `migrations/`.
- The session signing secret and key-encryption master key are loaded from the configured key file, generated on first start with restrictive permissions.

## Security Boundaries

- Public and private repository access checks happen in the service layer for API and Git requests alike.
- Remote actors never receive `admin` or ownership.
- Federation requests are verified for authenticity before authorization. Instance blocks are applied before event processing.
- Outbound federation fetches use an HTTPS-only SSRF-safe client that rejects loopback, private, link-local, and metadata addresses unless explicitly enabled for tests.
- Private events are delivered only to explicitly authorized instance origins and are never written to a public discovery/outbox path.
- Internal PR refs (`refs/nexora/pr/*`) are hidden from clients and rejected by the pre-receive hook.

## Phases

Phase 0: specification, schemas, scaffold. Phase 1: single-instance core forge. Phase 2: public federation. Phase 3: private federation and operational hardening. See [`docs/PLAN.md`](PLAN.md).
