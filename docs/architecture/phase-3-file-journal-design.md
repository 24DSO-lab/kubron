# Stage A File Journal Design

Status: approved for Stage A implementation by the project owner.

Scope: single-process File Store durability only. This design does not claim multi-process coordination and does not change existing domain JSON formats or the Critical Audit Journal.

## 1. State machine

Each logical mutation has a unique transaction directory:

```
<store>/journal/<transaction-id>/
  staged/
    000001.data
    000002.data
  intent.json
  COMMITTED
```

States are derived from durable artifacts rather than an independently mutable status field:

- **STAGING** — staged payloads are being written; no target data file may be changed.
- **PREPARED** — a valid, durable `intent.json` exists and all staged payloads it references are durable.
- **APPLYING** — one or more target files may have been replaced; the durable intent remains authoritative.
- **COMMITTED** — every target matches its declared new state and a durable `COMMITTED` marker exists.
- **CLEANUP** — committed transaction artifacts are being removed.

Transitions: STAGING → PREPARED → APPLYING → COMMITTED → CLEANUP. Recovery never rolls a PREPARED transaction back: it deterministically rolls it forward. This avoids needing to restore old bytes and makes recovery independent of which subset of replacements completed.

## 2. Intent and old/new state

The immutable, versioned intent contains:

- transaction ID and format version;
- ordered list of unique, normalized, store-relative target paths;
- operation per target (replace or delete);
- whether the target existed before preparation;
- SHA-256 of the old bytes when it existed;
- whether the target exists after the transaction;
- SHA-256 and size of each new payload;
- staged payload relative path for replacements;
- intended file mode;
- checksum of the canonical intent body.

Paths must be relative, clean, remain below the store root after resolution, and must not traverse symlinks. Duplicate target paths are rejected. The intent is immutable after publication. Existing data files retain their current JSON encoding and schema; only their replacement mechanism changes.

For a delete, the new state is absence and no staged payload is referenced. For a replace, the staged payload is the complete new byte sequence. The old digest is a precondition checked before the first replacement and during recovery when the target is still old.

## 3. Exact durable write sequence

All operations run while holding the one per-store Revision Coordinator. The coordinator is acquired before any repository-local mutex.

1. Validate paths and capture the old existence/digest for every target while the coordinator is held.
2. Create the transaction and staged directories with restrictive permissions.
3. Write each staged payload; set its final mode; fsync each file; close it.
4. fsync the staged directory and transaction directory.
5. Serialize the canonical intent with its checksum to a temporary file in the transaction directory.
6. fsync the temporary intent file; atomically rename it to `intent.json`; fsync the transaction directory and journal directory. This is the PREPARED durability point.
7. For each target in deterministic path order, verify its current state is either the declared old state or already the declared new state. For replace: create a temporary file in the target directory, copy/verify the staged payload, set mode, fsync, close, atomically replace the target, then fsync the parent directory. For delete: remove the target if it is still the old state, then fsync the parent directory. A missing target is acceptable only when the declared old state was absent or the target is already in its declared new (absent) state.
8. Verify every target matches the new state.
9. Write `COMMITTED` through a temporary file, fsync it, atomically rename it, and fsync the transaction directory.
10. Release the coordinator only after the terminal marker is durable.
11. Remove the committed transaction directory and fsync the journal directory. Cleanup failure does not undo a committed operation; the next startup retries cleanup.

The PREPARED intent is written only after all referenced staged files and their directory entries are durable. No target is modified before PREPARED.

## 4. Atomic replacement and durability

Temporary replacement files are created in the same directory as the target so rename stays on the same filesystem. The temporary file is fully written, chmodded, fsynced and closed before replacement. The parent directory is synchronized after rename or deletion.

The implementation must provide OS-specific replacement primitives. On Unix-like systems, same-filesystem rename plus file and directory fsync is used. On Windows, replacement must use an API with documented replace semantics (e.g. ReplaceFile/MoveFileEx with write-through where appropriate), and directory durability limitations must be documented and tested on Windows CI. A generic best-effort `os.Rename` or ignored directory-sync error is not sufficient to claim durable replacement. If the platform cannot confirm the required durability, the operation returns an error and the store fails closed for affected operations.

## 5. Recovery and idempotency

Recovery runs synchronously during File Store initialization, before repositories are made available. The Revision Coordinator is not exposed until recovery succeeds; therefore no CommitPlan reader or writer can observe a partially recovered store.

For each transaction directory:

- No `intent.json`: the transaction never crossed PREPARED. Since target mutation is forbidden before PREPARED, remove the orphan staging directory and synchronize the journal directory.
- Valid `intent.json`, no `COMMITTED`: roll forward in deterministic path order.
- Valid `intent.json` and `COMMITTED`: verify every target equals the declared new state, then clean up.
- Malformed/checksum-invalid intent, missing or corrupt staged payload, unsafe path, duplicate target, or an unexpected target digest: fail closed; retain evidence and do not discard the transaction.

For each target during roll-forward:
- If it already equals the new state, skip it.
- Otherwise it must equal the recorded old state (including expected absence); then apply the new state.
- Any third state is ambiguous and causes fail-closed recovery.

After applying all targets, verify the complete new state before writing COMMITTED. Running recovery repeatedly produces the same result. Recovery never reports a successful CommitPlan response; it only restores durable state during startup.

## 6. Crash matrix

| Crash point | Durable state on restart | Required recovery |
|---|---|---|
| Before staging is durable | No intent; partial staging possible | Remove orphan staging; targets unchanged |
| After staged files/directory sync, before intent | No intent; complete staging possible | Remove orphan staging; targets unchanged |
| During intent temp write | No published intent | Remove orphan staging; targets unchanged |
| After intent rename but before journal directory sync | Either no durable intent or complete durable intent, depending on filesystem outcome | If absent, targets must be unchanged; if present and valid, roll forward |
| After PREPARED durability, before first target | Valid intent, all old | Roll forward all targets |
| After each individual replacement/deletion | Valid intent, mixed old/new | Verify each target and roll forward remaining old targets |
| After all data replacements, before COMMITTED | Valid intent, all new | Verify and write COMMITTED |
| After COMMITTED durability, before cleanup | Valid intent + marker, all new | Verify and cleanup |
| During cleanup | Marker may remain or directory may be absent | Re-verify if present; cleanup idempotently |
| During recovery after any target | Valid intent, mixed old/new | Repeat roll-forward |
| During recovery after all targets, before marker | Valid intent, all new | Write marker and cleanup |
| Corrupt intent/staged data or third-state target | Ambiguous | Fail closed and preserve journal evidence |

A false successful response is prevented by returning success only after COMMITTED is durable. A process crash before that point yields no response; recovery completes the operation before the next process accepts requests.

## 7. Integrity, corruption, and fail-closed behavior

The intent checksum protects its canonical serialized body. Every staged payload is verified by size and SHA-256 before use. Target files are checked against old/new digests. Transaction IDs and paths are validated. Symlink traversal and path escape are rejected.

Any unresolved or ambiguous journal state blocks File Store initialization and therefore blocks CommitPlan. Recovery must not silently skip, quarantine, or delete an unresolved transaction. Diagnostic errors must identify the transaction ID and failure class without logging secret payloads.

## 8. Locking and coordinator rules

The store owns exactly one Revision Coordinator instance. All in-scope repositories receive that same instance. Coordinator lock order is:

1. shared Revision Coordinator;
2. repository-local mutex;
3. journal and filesystem operations.

The coordinator remains held until COMMITTED is durable. Recovery runs before repository publication, so it is exclusive by construction. Nested acquisition is prohibited; internal helpers accept an already-held operation context or are called only by the coordinator owner. Context cancellation is honored while waiting for the coordinator and before PREPARED. Once PREPARED is durable, the operation must finish roll-forward or leave the durable intent for mandatory startup recovery; it must never abandon an ambiguous partially applied operation and then continue serving requests.

This is single-process coordination only. The journal does not use a cross-process lock and makes no multi-process safety claim.

## 9. Compatibility and audit separation

Existing Target, Autonomy, Identity, Authorization, CredentialBinding, Plan and Approval JSON formats remain unchanged. The journal stores replacement bytes as opaque payloads and does not wrap or migrate domain documents. Existing readers continue to read the same JSON shape.

The Critical Audit Journal remains a separate protocol and storage area. It is not nested into, replaced by, or merged with this file transaction journal. Its Intent → Plan commit → Outcome lifecycle and reconciliation semantics remain authoritative for audit outcomes.

## 10. Implementation acceptance criteria

- The journal is initialized and recovered before any participating repository is exposed.
- All participating File repositories share the exact same coordinator instance.
- No target write can occur before durable PREPARED.
- Success is returned only after durable COMMITTED.
- Recovery is deterministic, idempotent, and fail-closed.
- Every durable boundary has a subprocess/restart test, including repeated recovery.
- Platform-specific replacement and directory durability behavior is explicit; unsupported guarantees fail closed.
- Existing JSON fixtures remain readable and byte/schema compatible.
- No PostgreSQL, domain contract, ADR, Critical Audit protocol, or unrelated production composition changes are made in Stage A.
