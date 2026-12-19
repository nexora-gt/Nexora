# NP/1 Test Vectors

These files are language-independent inputs for conformance tests.

| File | Schema | Expected |
|---|---|---|
| `event-issue-create-activity.json` | `schema/event.schema.json` | valid |
| `event-issue-comment-event.json` | `schema/event.schema.json` | valid |
| `event-invalid-missing-payload.json` | `schema/event.schema.json` | invalid |
| `discovery.json` | `schema/discovery.schema.json` | valid |
| `actor.json` | `schema/actor.schema.json` | valid |
| `repository.json` | `schema/repository.schema.json` | valid |
| `permission-matrix.json` | permission conformance | all cases match |
| `signature-ed25519.json` | RFC 9421 Ed25519 request signature | verifies at `verifyAt` |

The signing vector uses the RFC 8032 Ed25519 test seed
`9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60`. Its
public key is `11qYAYKxCrfVS/7TyWQHOg7hcvPapiMlrwIaaPcHURo=`. The signature
base is constructed from the exact `signatureInput`, method, URL, and headers
in the file; the HTTP body is signed via its `Content-Digest` value.

Go tests covering these vectors live in:

- `tests/protocol_test.go` (JSON Schemas)
- `internal/permission/permission_test.go` (permission matrix)
- `internal/federation/signing/vector_test.go` (HTTP signature)
