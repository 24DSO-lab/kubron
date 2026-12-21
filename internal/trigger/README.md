# Trusted trigger ingress — Lane A decision record

## Authentication profile

The current Web server's browser/session authentication and trusted-proxy settings do not provide a source identity for an external webhook. In particular, forwarded client-certificate headers are not an authenticated identity mechanism in this codebase. Lane A therefore selects an Ed25519 signed envelope rather than inferring a source from an IP address, browser session, arbitrary Authorization header, or forwarded certificate header.

- Protocol: `kubron-trigger-v1`; algorithm is fixed to Ed25519 and is not negotiated from the request.
- Key binding: a unique KeyID resolves to exactly one Source record, Organization and existing active `identity.PrincipalService`. The body SourceID and OrganizationID must exactly match that record.
- Canonicalization: the signed bytes use the `kubron/trigger/signature/v1\0` domain separator and fixed-width big-endian length-prefixed UTF-8 fields. ObservedAt is normalized to UTC RFC3339Nano. PayloadDigest uses a separate `kubron/trigger/payload/v1\0` domain separator over all typed event fields except the digest and signature.
- Parsing: bounded JSON, duplicate object keys rejected before typed decoding, unknown fields rejected, and trailing JSON values rejected. The envelope is closed; it contains no Action input, credential, grant, delegation, approval, execution identity, target selector list, script or Kubernetes request.
- Rotation: a new KeyID/public key is installed by a revision-fenced source update; the previous key is immediately invalidated (zero overlap in v1). Rollback requires a new revision and explicit key installation, never reactivation of a revoked key.
- Revocation: the source registry is consulted for every request; disabled/revoked sources and unknown keys fail closed. The authenticated receipt retains KeyID and source revision.
- Freshness: source-specific maximum age is bounded to 24 hours; future timestamps beyond two minutes are rejected. The inbox uniqueness constraint is the durable replay boundary.
- Failure behavior: missing source, malformed envelope, invalid signature, unavailable registry/inbox or ambiguous storage result never falls back to browser auth or unauthenticated ingestion.

## Storage and runtime boundary

PostgreSQL is the authority for source records and the tenant-scoped inbox. The backend reuses the existing `pgstore.Store` pool. The unique inbox key is (OrganizationID, SourceID, TriggerID); a digest conflict never overwrites the original receipt. Delivery is at-least-once; durable receipts and fencing do not claim exactly-once execution. The raw request body and signature are not persisted. The inbox exposes fenced processing leases and immutable terminal receipts. Each accepted receipt snapshots SourceRevision, canonical mapping digest, principal reference, source and principal Critical Audit event IDs, mutation ID and key ID. Source revocation does not erase historical receipts. `Ingress.ProcessingContext` restores the typed snapshot without exposing a mutable Source; `TriggerBackend.ValidateProcessingContextTx` is the final Plan-creation gate and holds the Organization fence, Source/principal and inbox locks (plus a DB-clock lease check) through the caller-owned Plan transaction.

The dedicated HTTP handler is registered by the Web server only when PostgreSQL is configured. It receives the same PostgreSQL TriggerBackend as Registry and Inbox; a missing backend keeps the endpoint unavailable. Per-source fixed-minute quotas are enforced atomically with inbox reservation by PostgreSQL using database time and a durable row. The handler only accepts a bounded JSON POST and persists a receipt; it does not resolve a target, create a Plan/Run, or dispatch Kubernetes work.

Lane E provides a bounded pending-receipt scanner and a fenced Worker loop. Listing is advisory; every candidate must still be claimed through Inbox. The Worker reloads the immutable ProcessingContext, delegates Plan/Run creation to a ReceiptProcessor, and marks the receipt completed only after receiving a valid durable Plan/Run handoff. Transient or ambiguous outcomes leave the lease to expire for fenced recovery; only explicit PermanentError values produce a rejection. The Worker itself never invokes Runner or dispatches Actions. Production scheduling remains disabled until the trusted target/facts resolver and the Lane D service composition are wired.

Server-side Action candidates are selected only from the registered SourceType + EventType + EventVersion mapping. The mapping does not bypass the Action Catalog or Policy gates.

## Remaining integration requirements

- The caller that mutates a source must authorize a human administrator, append the matching Critical Audit intent, invoke the revision-fenced repository mutation, then append the outcome. The PostgreSQL method verifies the exact audit intent before changing source trust.
- Lane E must register the handler only on the Web server and wire the same PostgreSQL Store's TriggerBackend as Registry and Inbox. A missing registry/inbox dependency must keep the endpoint unavailable.
- Trigger Ingress schema is active as migration `0035_trigger_ingress`; its rollback refuses to remove provisioned sources or receipts.
- The Lane E Worker is a scheduling/lease boundary only. The production `ReceiptProcessor` is not enabled until the frozen Autonomous Plan/Run composition and trusted target/facts resolvers are available.
- The processor must call `ValidateProcessingContextTx` in the same transaction that persists the Plan, after Lane C advisory locks and before releasing the Organization fence/receipt locks.
- A trusted owner/catalog and fresh Kubernetes target resolver are required. Lane A deliberately does not create Kubernetes clients or dispatch Actions. Events are signals, not desired-state documents: an older in-window event may only trigger a fresh target read and must never restore historical state.
