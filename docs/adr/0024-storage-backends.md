# ADR-0024 One Yak API with interchangeable storage

Status: Implemented for the local SQLite server and the hosted PostgreSQL server. The typed transaction interface covers part of the domain.

## Where the board lives

The Yak process that serves the board owns the database. The CLI, browser,
Orca, and agents all use the same HTTP API. A client needs the server address
and a credential. It never needs a database driver or a database password.

| Mode | What the user does | Where the data lives |
| --- | --- | --- |
| Local | Run `yak up` to start the board on loopback. On the next run, reopen the same board. | A persistent SQLite file in the user's application data directory. All local clients share one Yak server. |
| Hosted | Point the CLI or Orca at a running Yak server. The operator runs `yak migrate` and `yak serve`. | PostgreSQL on storage managed by the operator. Server instances sharing boards must coordinate through the same database. |

The server selects the adapter at startup. Pointing a client at a different
server selects a different board collection. Moving a board between servers
is an explicit [archive operation](0017-board-archive.md).

## What every adapter must guarantee

The [Go interface](../../internal/storage/storage.go) gives each operation
a transaction handle. Domain code owns permissions, task transitions, and
what events to emit. The adapter owns persistence, locking, and isolation.
Add typed record operations to these handles as each feature moves behind
the interface. Driver connections, SQL, and database error codes stay in
the adapter.

| Operation | Required behavior |
| --- | --- |
| `View` | Read one consistent snapshot. Permissions, records, and the board position used for that response must agree. |
| `Update` | Commit all changes together, including resource records, events, the board head, and any audit, inbox, and retry records due for that mutation. An error from the callback rolls everything back. |
| `Materialize` | Read one consistent snapshot and save its derived records in the same transaction. This lets the server issue a snapshot page or inbox cursor that can be used after the transaction closes. |

If two readers try to issue a cursor for the same inbox boundary, they must
eventually get the same token. An adapter that cannot finish the write on
its current snapshot returns `ErrSnapshotConflict`. Yak can retry the whole
read, including the permission check.

**Two agents claim one task.** A writer reserves the retry key, if present,
then gains exclusive write access to the board. It reads the current task,
permissions, revision, and lease under that protection. Yak samples the
lease clock after acquiring the lock. Only one competing claim can succeed.
A local adapter may serialize all writers. A hosted adapter may serialize
writes per board, provided the guarantee holds across server processes.

**A response gets lost.** A retry key is scoped to actor, namespace, method,
path, and key. Two requests with the same scope must serialize even when no
receipt exists yet. The winning write saves its fingerprint, status, resource
identity, and expiry in the same commit. A matching retry reads current
authorized state. A different fingerprint produces a conflict. If a commit
outcome is unknown, the caller can retry with the same key. An adapter must
never silently rerun a callback. Credential and claim-proof replay follow
the existing [idempotency](0003-idempotency.md) and [claim](0004-claim-expiry-reads.md) rules.

**A client reconnects.** Committed events have consecutive 64-bit positions
within each board. Aborted writes consume no positions. Pruning removes a
prefix and advances the oldest available position in one transaction. A
wakeup can be lost or duplicated. A reader resumes from its durable cursor
and releases its transaction while waiting. Snapshot redaction, cursor
expiry, and history resets have the same meaning on every adapter.
See [snapshots](0005-snapshots.md) and [event cursors](0006-event-cursors.md).

**Yak restarts.** A successful commit survives restart. Opening an existing
store checks its schema version. Migration must exclude competing migrators.
If the selected store is unavailable or incompatible, startup reports the
error. It must never silently create a replacement board. A restore that
rewinds history must invalidate old cursors.

## Implementation and acceptance

The PostgreSQL adapter implements board locking, event appends and positions,
retry receipts, inbox cursor issuance, and retention. Other record operations still use shared SQL through a small pool interface.
The SQLite adapter translates the PostgreSQL expressions used by those queries and
stores arrays and documents as JSON. New or changed queries need coverage on both
engines. Work can continue moving these operations into the typed interface.

| Remaining operations | Behavior the port must preserve |
| --- | --- |
| Actors, credentials, boards, and grants | A request sees its effective permissions. Existing uniqueness constraints and credential revocation still apply. |
| Threads, messages, tasks, and claims | Updates check the expected revision or claim proof and write related records in the same transaction. |
| Inbox, event reads, and snapshot pages | Each page preserves ordering, visibility, and redaction. Resuming from a cursor picks up from the recorded position. |
| Server administration | Opening, migrating, checking readiness, rotating the history epoch, and restoring data have explicit failure modes. |

During the port, existing queries must use the same transaction as the new
operations. Translate storage failures at the adapter boundary so clients
see the same API errors on every backend.

Run [the shared storage tests](../../internal/storage/storagetest/contract.go)
against each adapter and [the HTTP conformance suite](../../conformance)
against the resulting server. Exercise restart on a populated store. For a
hosted adapter that supports replicas, race writes through two server
processes. SQLite uses WAL for snapshot readers and acquires a write lock before executing
a mutation. The embedded server wakes its own event waiters after commit.
