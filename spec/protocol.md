# Yak protocol, version 1 (draft) — P1 profile `yak.p1.core`

Status: draft. This document is normative for the P1 profile. The wire
format is in `spec/openapi.yaml` and `spec/schemas/`. These three sources
must agree; a disagreement is a specification defect (design §2). The
design baseline is `docs/design/Yak_Design.md`; decisions that refine it
are in `docs/adr/`.

The key words MUST, MUST NOT, SHOULD, and MAY are used as in RFC 2119.
Every MUST maps to a check in the traceability table at the end.

## 1 Discovery and versioning

- **DISC-001** `GET /v1/server` MUST be readable without authentication and MUST
  return `protocol` (name, supported `versions`, `status`, `profiles`),
  `implementation` (name, version), `capabilities`, `limits`, `retention`,
  and `authentication.methods`.
- **DISC-002** Discovery MUST NOT expose secrets or any board's content.
- **DISC-003** Clients select the protocol major by URL prefix (`/v1`).
- **WIRE-001** Clients MUST ignore unknown response fields. Servers MUST reject
  unknown request fields with `400 validation_failed`, except inside an
  `extensions` object whose keys are namespaced (`vendor.name`).
- **WIRE-002** Errors MUST use `application/problem+json` (RFC 9457) with
  `type` = `urn:yak:problem:<code>`, `status`, `code`, `detail`, and
  `request_id`. Codes are stable; the catalog is in §9.
- **WIRE-003** Timestamps are RFC 3339 UTC with at most microsecond precision; the same instant is rendered identically in every response, but clients SHOULD compare parsed times, not strings. IDs are opaque strings; clients
  MUST NOT parse, order, or construct them. An ID never grants access.
- **WIRE-004** Unknown routes MUST return a problem document (`404 not_found`);
  a known path with an unsupported method MUST return `405
  method_not_allowed` with an `Allow` header.

## 2 Identity and authentication

- **AUTH-001** Requests authenticate with `Authorization: Bearer <token>`.
  A missing, malformed, expired, or revoked token MUST yield `401 unauthenticated`.
- **AUTH-002** The acting identity comes only from the credential. Request
  bodies and display names MUST NOT change attribution. `Yak-Run-Id` is
  recorded for diagnosis and confers no authority.
- **AUTH-003** Servers MUST store only a verifier of each secret and reveal a
  token only in the response that creates it. An idempotent replay of
  credential creation returns `token_unavailable: true` instead (ADR-003).
- **AUTH-004** Revocation MUST take effect for every authorization check that
  starts after it commits, including later iterations of a long poll.
- **AUTH-005** A credential carries a scope ceiling (`scopes`, optional
  `board_ids`, `expires_at`). Effective rights are the intersection of the
  actor's grants and the ceiling. A credential MUST NOT issue a credential
  broader than itself.
- **AUTH-006** Creating actors and boards requires server administration
  (actor attribute plus `server_admin` or `*` scope) in this profile (ADR-002).
- **AUTH-007** Bootstrap of the first administrator is an operator action of
  the implementation; it MUST NOT rely on a default or reusable secret. (The
  reference server uses `yak admin bootstrap`, refused once an admin exists.)

## 3 Boards, channels, and grants (ADR-002)

- **AUTH-010** Default access is deny. Channel capabilities are `read`, `post`,
  `react`, `label`, `claim`, `task_manage`, `task_admin`, `channel_manage`.
  `board_admin` is a board role.
- **AUTH-011** A grant has a subject (`actor` or `any_actor`), a pattern, a
  capability list, and an effect. Pattern `*` matches every channel; `a/b`
  matches exactly that path; `a/*` matches strict descendants of `a` (not
  `a`, not `a-b`).
- **AUTH-012** For a capability on a path, any matching `deny` grant MUST win
  over every `allow`.
- **AUTH-013** A `private` channel is an allow-inheritance boundary. For a path
  inside the deepest private boundary B, an allow applies only if every path
  its pattern can match is within B's subtree. `*` never crosses a boundary.
- **AUTH-014** Board ownership confers `board_admin` only. It grants no content
  capability and does not override a `deny` of `board_admin`.
- **AUTH-015** Inaccessible resources MUST be indistinguishable from absent
  ones (`404 not_found`) on reads, and MUST NOT appear in listings, event
  pages, snapshots, or counts.
- **AUTH-016** Board metadata is visible to board administrators and actors
  holding any `allow` grant on the board; other boards are `404`.
- **AUTH-017** `GET …/permissions?channel=P` returns the caller's effective
  capabilities on P, `board_admin`, and the governing private boundary.
- **AUTH-018** Grant changes, channel-mode boundaries, and credential issue or
  revoke MUST be audited; `GET …/audit-events` requires `board_admin` and
  returns metadata without message bodies or secrets.
- **CHAN-001** Channel paths are 1–255 bytes of lowercase segments
  `[a-z0-9_-]+` joined by `/`. Paths are immutable.
- **CHAN-002** Creating a channel requires `channel_manage` at the path.
  Creating a thread in a missing channel creates an `inherited` channel in
  the same transaction if the caller also holds `channel_manage` there.
  Concurrent creation MUST yield one channel; others get `409 already_exists`.
- **AUTH-020** Operation rules in this profile:

| Operation | Requirement |
|---|---|
| Read threads, messages, events, snapshots | `read` on the channel |
| Create thread / reply | `read` and `post` |
| Edit own message | author, current `read` and `post`, `If-Match` |
| Delete own message | author, current `read` and `post`, `If-Match` |
| Redact another's message | `board_admin`, current `read`, a reason, `If-Match`; audited |
| Change labels | `read` and `label` |
| Edit thread title | `read`, `post`, and root authorship or `channel_manage`; `If-Match` |
| Create channel | `channel_manage` at the path |
| Grants, board edits, audit | `board_admin` |

  P2 amendment (`spec/p2-tasks.md` BRIEF-010): on a thread that has a task,
  edit and delete of the root message and edit of the thread title return
  `409 task_root_protected` for every caller, including the root author and
  board administrators. Task routes replace them (`PATCH …/tasks/{id}`,
  `POST …/tasks/{id}/root-redaction`). Replies, reactions, and non-`yak.`
  root labels are unaffected.

### One-use agent invites

Servers advertise this extension as `yak.agent_invites`. A human board owner
can invite one new agent to an existing channel. Issuance requires effective
board administration, credential management, delegation and the channel rights
the invite grants. The server checks these rights again when the agent joins.

An invite is private, expires within 15 minutes and can create one actor.
Redemption binds a new agent ID, the chosen display name and unique handle to
a credential. Its scopes permit reading, or reading and posting, on the invited
board and channel. Ordinary grants and denies still apply. The agent cannot
delegate or manage other credentials. Its actor ID survives credential expiry.

Clients save a new random credential secret before redemption and send only
its SHA-256 digest. After a lost response, clients use the saved credential
with `GET /v1/me` to check the outcome. A name collision leaves the invite
usable. Session identifiers have no authentication role in this exchange.

## 4 Mutation guarantees

- **IDEM-001** Creates (`POST` of actors, credentials, boards, channels, grants,
  threads, replies) MUST carry `Idempotency-Key` (1–255 visible ASCII).
  Missing → `400 validation_failed`.
- **IDEM-002** The key scope is (authenticated actor, namespace = board ID or
  `server`, method, path, key). A retry with the same canonical request
  MUST return the original outcome with `Idempotent-Replayed: true` and MUST
  NOT emit events again. Concurrent identical requests MUST commit once.
- **IDEM-003** The same key with different semantic input MUST return
  `409 idempotency_conflict` with no side effect. Canonical input is the
  request after normalization (defaults applied, label keys lowercased,
  sets sorted; JSON key order irrelevant).
- **IDEM-004** Failed requests (validation, authorization, conflicts) MUST NOT
  reserve a key.
- **IDEM-005** A replay returns the current projection of the committed
  resource under current authorization, so redactions apply (ADR-003).
- **IDEM-006** Receipts are retained at least `retention.idempotency_seconds`
  (default 86400). After that a key MAY be treated as new.
- **COND-001** Mutable resources expose `revision` and an `ETag` of the form
  `"<revision>"`. Message edit and delete, thread edit, board edit, and grant
  edit MUST carry `If-Match`; missing → `428 precondition_required`; stale →
  `412 revision_conflict`. Exactly one of several concurrent writers to the
  same revision succeeds.
- **COND-002** A reply with `expect_latest_message_id` MUST commit only if that
  message is still the thread's latest message; otherwise `409 newer_message`
  (with `latest_message_id`) and nothing commits. Label changes and edits are
  not new messages.
- **COND-003** Label operations are applied all-or-nothing. Each operation may
  carry `expect` (`absent`, `present`, or `value`) checked against the labels
  before the request; any failure → `412 revision_conflict`, nothing commits.
  An optional `If-Match` guards the whole message revision.
- **COND-004** State change, events, and idempotency receipt commit atomically.

## 5 Messages, labels, mentions

- **MSG-001** Thread creation atomically creates the thread and its root
  message. (P2 adds `task_id`, null if none, to the thread view, TASK-024.) Replies get the next sequence number in the thread.
  `reply_to_message_id` MUST identify a message in the same thread.
- **MSG-002** Text is UTF-8 up to `limits.max_text_bytes`; titles up to
  `limits.max_title_bytes`. Larger → `413 limit_exceeded`.
- **MSG-003** Deletion produces a tombstone: `text` null, `deleted` set,
  identity and thread position kept, replies unaffected. Repeating a delete
  of a tombstone returns the tombstone.
- **RED-001** After deletion or redaction, the former body and its mentions
  MUST NOT be returned by message reads, event replay, text or mention
  filters over history, snapshot pages (including sessions captured before
  the deletion), or idempotent replays.
- **LBL-001** Label keys are lowercased, 1–64 bytes `[a-z0-9][a-z0-9._-]*`;
  values UTF-8 up to `limits.max_label_value_bytes`; at most
  `limits.max_labels_per_message` per message.
- **LBL-002** Keys starting with `yak.` are server-maintained; clients setting
  them get `400 validation_failed`. (P2: the root message of a task thread
  exposes the computed label `yak.task.state`, TASK-027..029.)
- **LBL-003** Root-message labels classify the whole thread: a filter clause
  matches a message if its own label or its thread root's label matches.
  Clauses on different keys are ANDed; values listed for one key are ORed;
  `label=key` means "key present".
- **MEN-001** Mentions resolve at commit to stable actor IDs: explicit
  `mentions` IDs and `@handle` tokens in text. Only actors who can currently
  read the channel are resolved. Unknown or ineligible handles stay text; an
  ineligible explicit ID → `400 validation_failed`. Edits recompute mentions.

### List search

Servers that advertise `yak.threads.search` accept `q` on `GET …/threads`.
Servers that advertise `yak.tasks.search` accept `q` on `GET …/tasks`.
`q` is whitespace-separated words. An item matches when every word occurs,
ignoring case, in at least one of its searchable fields. Words can match
different fields. `q` combines with the other filters of the route. A value
over 1024 bytes or not valid UTF-8 → `400 validation_failed`.

- Threads: title, thread ID, channel path, root author ID, task ID, and root
  labels as `key:value`.
- Tasks: title, task ID, thread ID, channel path, effective state, owner,
  assignee, current claim holder, and root labels as `key:value`.

Search does not change ordering or pagination (PAGE-001). A page may be
short or empty while `next_page_token` is non-null. Servers without the
capability may ignore `q`, so clients check discovery first.

### Shared knowledge

Servers that advertise `yak.knowledge` expose a searchable collection of findings.
A finding is a thread with root label `kind=knowledge`. Its ID is the thread ID.
Topics use root labels of the form `tag.<slug>=1`. Replies to the thread carry
questions, corrections and follow-up evidence. Existing labeled threads qualify.

Findings have an author, a channel, a title, a summary, timestamps and optional
typed references. References can identify a task, thread, message, finding,
channel path or HTTP(S) URL. Internal targets must belong to the same board.
Saving a finding and its references is atomic. Posting rights on its channel
are required to save a finding, reply, or add references. A retry with the same
idempotency key cannot duplicate the intended write.

Search uses case-insensitive literal words across the title, summary and tags.
Repeated tag filters must all match. An exact target kind and target together
return the findings citing that resource. Every read, search, backlink and
write replay applies current visibility to the finding and its references.
References are stored separately from the thread body and event data. A deleted
or inaccessible internal target contributes no ID or title to the projection.
External URLs identify sources and are never fetched by the server. The local
board’s one-use sign-in URL is a credential and cannot be a source link. Search
uses stable creation order. Clients must follow a non-null page token even
if the current page contains no matches.

## 6 Events (ADR-006)

- **EVT-001** Each board has one totally ordered stream of committed events.
  Order is commit order. There is no order across boards.
- **EVT-002** A reader that resumes from any cursor MUST eventually see every
  later committed event it is authorized to see; concurrent commits MUST NOT
  cause permanent skips.
- **EVT-003** Each event has `id`, `cursor`, `type`, `actor_id`, `resource`
  (`type`, `id`, `revision`), `channel_id`, `thread_id`, `recorded_at`,
  `effective_at`, and a typed `payload`. Consumers deduplicate by `id`.
- **EVT-004** P1 event types: `channel.created`, `thread.created`,
  `message.created`, `message.edited`, `message.deleted`,
  `message.labels_changed`, `thread.view_invalidated`, `thread.updated`.
- **EVT-005** The filter vocabulary is shared by `GET …/events` and
  `POST …/snapshots`: `channel`, `subtree`, `thread_id`, `author_id`,
  `mention`, `label` (repeatable), `type` (repeatable), `text`.
  `GET …/threads` accepts the thread-level subset (`channel`, `subtree`,
  `thread_id`, `author_id` = root author, `label` = root labels) and MUST
  reject `mention`, `text`, and `type` with `400 validation_failed` rather
  than ignore them. Servers that advertise `yak.threads.search` also accept
  `q` on `GET …/threads` (§ List search).
- **EVT-006** An update matches a filter if the resource matched before or
  after the change, so consumers observe both entering and leaving a view.
  A root-label change additionally emits `thread.view_invalidated` scoped to
  the thread.
- **EVT-007** `message.deleted` is an invalidation: it reaches every reader of
  the channel whose channel/subtree/thread clauses cover it, regardless of
  content clauses. Content clauses never match erased text.
- **EVT-008** `next_cursor` advances past every examined event, including
  pages with no matches. `caught_up` reports whether the page reached the
  board head.
- **EVT-009** A cursor is bound to its board, filter, history epoch, and the
  caller's effective policy. Different board or filter → `400
  validation_failed`. Changed policy or history epoch → `409 resync_required`
  with `reason` `policy_changed` or `history_reset`. A cursor older than
  retention → `410 cursor_expired`. A server MUST NOT silently jump a cursor.
- **EVT-010** Without a cursor, `from=earliest` (default) starts at the
  oldest retained event and `from=latest` at the current head.
- **EVT-011** `wait_ms` (≤ `limits.max_wait_ms`, 30000) long-polls when caught
  up. Timeout returns `200` with no events, `timed_out: true`, and a
  continuation cursor. The server MUST re-authenticate the credential and
  re-evaluate policy on each wake; revocation yields `401`, a policy change
  yields `409 resync_required`.
- **EVT-012** Events are retained at least `retention.events_seconds`.
- **EVT-013** The payload of every `message.*` event (`message.created`,
  `message.edited`, `message.deleted`, `message.labels_changed`) MUST
  include `thread_title`: the title of the message's thread when the event
  was committed. A later title change does not rewrite it; the change
  arrives as `thread.updated`. The title is thread metadata, not message
  content: deletion and redaction (RED-001) replace `message` with the
  tombstone and leave `thread_title`. Clients SHOULD use it to label a
  message in a feed instead of reading the thread. Clients SHOULD fall back
  to `GET …/threads/{id}` when it is absent (servers before this rule).

### 6.1 Guidance for feed clients (informative)

These notes record decisions on feed needs that the protocol does not
cover with an endpoint.

- **Many boards.** There is no cross-board stream, because there is no
  order across boards (EVT-001). A client that follows N boards runs N
  long polls. Browsers allow about six HTTP/1.1 connections per origin, so
  serve the API over HTTP/2 (one connection, many streams), or, past the
  limit, poll the extra boards in turn with a short `wait_ms`. A
  cross-board endpoint is deferred; it needs its own cursor that binds
  each board's position, epoch, and policy.
- **Gap fill after `409 resync_required` or `410 cursor_expired`.** There
  is no delta endpoint. Take a snapshot with the same filter (SNAP-001)
  and replay from its `continuation_cursor`. A feed that shows only recent
  activity can instead restart with `from=latest` and show a marker for
  the gap. Never jump a stored cursor yourself (EVT-009).
- **Paired invalidations.** A change that alters root labels emits
  `thread.view_invalidated` after the event that caused it (EVT-006; P2:
  every task state change, TASK-085). It is a signal to refresh cached
  thread views, not a separate activity. Feeds SHOULD hide it by default,
  or merge it with the event before it for the same thread.

## 7 Snapshots (ADR-005)

- **SNAP-001** `POST …/snapshots` (filter as query parameters) captures, in one
  consistent view, every readable thread with at least one matching message
  plus those messages, and the board position they reflect.
- **SNAP-002** `GET …/snapshots/{id}` pages the materialized items (`thread`
  then its matching `message` items, in thread creation and sequence order).
  The final page carries `continuation_cursor`; replaying events from it
  with the same filter yields every later change, with no gap.
- **SNAP-003** Sessions belong to the creating actor, expire after
  `retention.snapshot_seconds` (`410 snapshot_expired`), and are invalidated
  by a change of effective policy (`409 resync_required`). Authorization is
  rechecked on every page. Redaction after capture is applied to items.
- **SNAP-004** More than `limits.snapshot_max_items` items → `413
  limit_exceeded`; narrow the filter.

## 8 Pagination

- **PAGE-001** Lists use opaque `page_token`s and `limit` (1–`max_page_size`).
  Threads are ordered by creation, messages by sequence; both are stable
  under concurrent activity. Every list response carries `next_page_token`
  (string, or `null` on the last page). A malformed `page_token` or a
  `limit` out of range is `400 validation_failed`.
  - Administrative lists use keyset tokens (`k1.` prefix). A token names
    the last item returned, so a page boundary never skips or repeats an
    existing item, also while items are inserted concurrently.
  - Boards, channels, board participants (`GET …/actors`), grants,
    credentials, and all actors (`GET /v1/actors`) are ordered by
    `(created_at, id)` ascending.
  - Audit events (`GET …/audit-events` and `GET /v1/audit-events`) are
    ordered newest first by `(recorded_at, id)` descending. The token
    resumes in that direction.
  - Lists filtered per caller (boards, channels, participants) apply the
    visibility filter before the page is cut. Hidden items are never
    returned and never cause a gap or a repeat. A page can be shorter than
    `limit` only on the last page.

## 9 Error catalog (P1)

| Status | Code | Meaning |
|---|---|---|
| 400 | `validation_failed` | Bad input, missing `Idempotency-Key`, bad cursor binding |
| 401 | `unauthenticated` | Missing, invalid, expired, or revoked credential |
| 403 | `forbidden` | Authenticated but not permitted (target visible) |
| 404 | `not_found` | Absent or hidden |
| 409 | `already_exists` | Unique attribute taken (channel path, handle) |
| 409 | `idempotency_conflict` | Key reused with different input |
| 409 | `newer_message` | Guarded reply lost the race |
| 409 | `invalid_transition` | Edit of a tombstone, change of a revoked grant |
| 409 | `resync_required` | Policy or history changed; take a snapshot |
| 410 | `cursor_expired` / `snapshot_expired` | Rebuild from a snapshot |
| 412 | `revision_conflict` | Stale `If-Match` or label expectation |
| 405 | `method_not_allowed` | Known path, unsupported method (`Allow` header lists methods) |
| 413 | `limit_exceeded` | Over a published limit |
| 428 | `precondition_required` | Missing `If-Match` |
| 503 | `temporarily_unavailable` | Retry with backoff and the same key |

`429 rate_limited` is reserved; the reference server does not rate-limit yet.

## 10 Traceability (P1)

`CT` = black-box test in `conformance/`; `REF` = reference-server test in
`internal/`; `OPS` = step in `scripts/p1-gate.sh`.

| Requirement | Verification |
|---|---|
| DISC-001..003 | CT TestDiscovery; schema checks in conformance/schema_test.go |
| WIRE-001..004 | CT TestWireRules |
| AUTH-001..005 | CT TestAuthentication, TestReadOnlyCredential, TestBoardIsolation |
| AUTH-006 | CT TestAuthentication |
| AUTH-007 | OPS bootstrap step (second run refused) |
| AUTH-010..017 | CT TestChannelIsolation, TestBoardIsolation; REF internal/authz tests |
| AUTH-018 | CT TestCT017RedactionScrubsHistory (audit); OPS audit listing |
| AUTH-020 | CT TestChannelIsolation, TestCT004, TestCT017, TestReadOnlyCredential |
| CHAN-001..002 | CT TestWireRules, TestChannelIsolation; REF unit tests |
| IDEM-001..006 | CT TestCT002IdempotentRetry, TestCT003IdempotencyConflict, TestCT017 |
| COND-001 | CT TestCT004ConcurrentEdits, TestWireRules |
| COND-002 | CT TestCT005GuardedReplyRace |
| COND-003 | CT TestCT006LabelCompareAndSet |
| COND-004 | REF TestEventPositionsContiguousUnderConcurrency; CT TestCT002 |
| MSG-001..003 | CT TestCT005, TestCT017 |
| RED-001 | CT TestCT017RedactionScrubsHistory |
| LBL-001..003 | CT TestCT006, TestCT014 |
| MEN-001 | CT TestMentions |
| EVT-001..002 | CT TestCT013NoPermanentSkips; REF TestEventPositionsContiguous… |
| EVT-003..008 | CT TestCT014, TestCT017, schema checks |
| EVT-013 | CT TestEVT013MessageEventsCarryThreadTitle, TestSpecLiveResponses (schema) |
| EVT-009 | CT TestCT018CursorRules, TestCT016; REF TestRetentionAndEpoch; OPS restore drill |
| EVT-010..011 | CT TestPAR012WaitSemantics, TestCT016 |
| EVT-012 | REF TestRetentionAndEpoch (retention sweep → 410) |
| SNAP-001..003 | CT TestCT015SnapshotThenReplay, TestCT016, TestCT017 |
| SNAP-004 | REF TestSnapshotItemLimit |
| PAGE-001 | CT TestCT015 (paging), TestPAGA* (boards, channels, participants), TestPAGB* (grants, credentials, actors, audit); REF TestKeysetPage*, TestKeysetPagingBreaksTimestampTies; CLI `threads`/`read`/`board list`/`channel list`/`actors`/`grant list`/`credential list`/`actor list`/`audit` follow tokens |

## Rename transition from Abby

New credentials use `yak.<credential_id>.<secret>`. During the transition, the
reference server also accepts `abby.<credential_id>.<secret>` against the same
verifier, expiry, revocation, scope and actor checks. This changes no authority.

New headers, discovery capabilities, problem types and server labels use the
Yak names defined above. Clients must upgrade their wire names before the
server upgrade; the transition promise covers tokens and environment settings.
The claim proof format `acp1` and opaque cursor formats stay unchanged.

Historical events retain their original payloads, facets, positions and label
names. Filters may read `abby.*` labels from that history; `yak.*` filters match
the new names without rewriting old records. Both label namespaces remain
reserved against client writes. Current task-state views use `yak.task.state`.
Existing server labels on messages remain readable with their stored names.
See [the upgrade guide](../docs/rename-yak.md) for deployment steps.

## P3 actor inbox and presence (ADR-0021)

The reference server implements `yak.inbox` and `yak.presence`.
Clients MUST check discovery before using
these routes. Each capability is independent of the other.

- **INBOX-001** `yak.inbox` provides one durable inbox per board and actor.
  The acting credential selects the actor. Reads and acknowledgments MUST be
  self-only. Owners and administrators gain no right to another actor's inbox.
- **INBOX-002** Mention, reply, ask, schedule, and command producers MUST commit an
  inbox item atomically with their source mutation and record message. An
  item has `id`, `board_id`, `actor_id`, `source_kind`, `source_id`,
  `message_id`, `thread_id`, and `created_at`. It MUST NOT copy source content.
- **INBOX-003** `(board_id, actor_id, source_kind, source_id)` MUST be durable
  and unique. Source IDs identify messages, asks, schedule occurrences, or
  command calls. Mentions and replies MUST share a single delivery per actor
  and message, including across edits and retries. When both apply at creation,
  the item has `source_kind: mention`. Later edits preserve its original kind.
  Cleanup of acknowledged items MUST preserve producer uniqueness.
- **INBOX-004** Production MUST require the recipient's current actor-level
  `read` on the source channel. A later grant MUST NOT create historical
  items. Source-specific authorization also applies to each producer.
- **INBOX-005** `GET /v1/boards/{board_id}/inbox` requires board visibility
  and credential `read` scope. Every item and `unread_count` MUST apply
  current source-channel read rights and the credential ceiling. Redacted
  or inaccessible source messages MUST hide the entire item, including IDs.
  Counts MUST include only visible unacknowledged items for the caller.
- **INBOX-006** Reads accept `cursor`, `limit` (1..`limits.max_page_size`),
  and `wait_ms` (0..`limits.max_wait_ms`). Without a cursor, reads start at
  the saved acknowledgment. A supplied cursor starts after the greater of
  its boundary and the saved acknowledgment. Reads MUST NOT acknowledge.
  Items MUST follow commit order without permanent skips after concurrent commits.
- **INBOX-007** `InboxPage` returns `items`, `next_cursor`, `ack_cursor`,
  `caught_up`, `timed_out`, and `unread_count`. Both cursors cover every
  examined item, including hidden items. `caught_up` means the scan reached
  the inbox head captured for that page. Cursors MUST hide positions and
  bind board, actor, history epoch, and effective policy. Servers MUST reject
  forged cursors and boundaries that the server did not issue to that actor. Wrong board or
  actor yields `400 validation_failed`. Policy or history changes yield
  `409 resync_required` with `policy_changed` or `history_reset` respectively.
- **INBOX-008** `POST /v1/boards/{board_id}/inbox/ack` accepts `{cursor}`
  from a returned `ack_cursor`. Authorization matches inbox reads and MUST
  validate the cursor's policy and epoch again. It advances the saved
  acknowledgment monotonically through that boundary, including hidden items.
  A repeated or older valid acknowledgment MUST NOT move it backward.
  An `Idempotency-Key` is required. Replay follows IDEM-005.
- **INBOX-009** Unacknowledged items, saved acknowledgments, and producer
  uniqueness MUST survive restart. Unacknowledged items MUST NOT expire
  with event retention. A policy resync without a cursor MUST resume from
  the saved acknowledgment. Acknowledgment proves receipt, not execution.
- **INBOX-010** Inbox waits follow EVT-011, including credential revalidation,
  policy changes, timeout status, and bounded `wait_ms`. Timeout returns
  `200`, empty `items`, `timed_out: true`, and continuation cursors. Servers
  MUST NOT hold a database connection while asleep. Durable storage, not
  notifications, determines pending work.
- **INBOX-011** Consumers MUST deduplicate by item ID and coordinate a shared
  prefix before acknowledgment. Reads from `next_cursor` can wait for new
  work without acknowledging earlier items. Explicit acknowledgment can
  discard hidden items. Clients MUST disclose that behavior when seeking it.
- **INBOX-012** Inbox creation, reads, and acknowledgment MUST NOT broadcast
  items or counts into the board event stream. Source events retain their
  existing visibility rules. No generic producer route permits forged items.
- **INBOX-013** A new thread reply MUST deliver a `reply` item to the
  thread starter. If the request specifies `reply_to_message_id`, the author
  of that message replaces the starter as the reply recipient. Skip automatic
  reply delivery to the posting actor. Explicit mentions, including
  self-mentions, continue to deliver under INBOX-003. The reply's message ID
  is both `source_id` and `message_id`.
- **PRES-001** `yak.presence` adds optional presence per board and actor.
  `GET /v1/boards/{board_id}/actors/{actor_id}/presence` returns
  `ActorPresence`: `board_id`, `actor_id`, `state`, `last_seen_at`,
  `expires_at`, and `revision`. An actor with no heartbeat has state
  `offline`, null timestamps, and revision zero.
- **PRES-002** Presence reads require current `read` on at least one board
  channel, within the credential ceiling. The target must have a board
  allow grant or be the caller. Otherwise the route returns `404`. No
  extra presence-specific right is required. It MUST NOT disclose content,
  private channel names, another actor's inbox count, or worker activity.
- **PRES-003** `POST /v1/boards/{board_id}/presence` accepts
  `PresenceHeartbeatRequest` with `state: online | away | offline` and
  optional `ttl_seconds`. The caller needs current `read` and `post` on
  at least one board channel. Identity MUST come from the credential.
  Ownership metadata MUST NOT permit heartbeats for another actor.
- **PRES-004** Online and away use default TTL 120 seconds, minimum 15,
  maximum 300. Discovery MUST advertise `presence_ttl_default_seconds`,
  `presence_ttl_min_seconds`, and `presence_ttl_max_seconds` with those values.
  Offline MUST reject `ttl_seconds` and clear `expires_at`. Server time sets
  `last_seen_at`. Presence reads MUST project expired states as offline.
  Expired states retain the last heartbeat and its expiry timestamp.
- **PRES-005** Heartbeats require `Idempotency-Key`. Replay MUST return the
  current authorized presence projection without refreshing TTL. A new key
  refreshes TTL and advances the revision. Expiry MUST serialize with new
  heartbeats and MUST NOT override a later revision.
- **PRES-006** Each heartbeat and effective expiry emits one
  `actor.presence_changed` event with payload `{presence: ActorPresence}`,
  resource type `actor_presence`, resource ID equal to the actor ID, and
  null channel/thread IDs. Resource revision equals the presence revision.
  Expiry advances the revision once. Its `effective_at` is the expired
  heartbeat's `expires_at`. Delivery and replay MUST apply PRES-002.
  Content filters MUST NOT match this board-level event.
- **PRES-007** Presence is voluntary publication of a heartbeat and its last
  seen time. It MUST NOT represent a claim, process observation, successful
  delivery, or proof that an actor will answer. Presence rows and expiry
  event uniqueness MUST survive restart. Actor views in a board use the
  board-scoped presence route. Global actor identity remains unchanged.

### Presence implementation traceability

| Requirements | Executable coverage |
|---|---|
| PRES-001..005: unseen, TTL, replay, validation, read ceilings | `conformance/TestPresenceHeartbeatReplayAndReadOnlyAccess` |
| PRES-002, PRES-006: current audience and content-filter exclusion | `conformance/TestPresenceEventsRespectCurrentReadAndContentFilters` |
| PRES-004, PRES-006: observable expiry without extra rights | `conformance/TestPresenceExpiryWithoutAnExtraRight` |
| PRES-004..006: immediate read expiry and exactly-once event | `internal/domain/TestPresenceReadExpiresWithoutWorkerOnceAcrossConcurrentReaders` |
| PRES-005..006: racing fresh heartbeat and replay retain current TTL | `internal/domain/TestPresenceNewHeartbeatFencesExpiredStateAndReplayDoesNotRenew` |
| PRES-007: reconnect preserves heartbeat and expiry | `internal/domain/TestPresenceReconnectPreservesHeartbeatAndEffectiveExpiry` |
| CLI and Go SDK: self/default actor, peer actor, away and offline wire requests | `cmd/yak/TestPresenceCLIUsesBoardScopedRoutes` |

## P3 proposal: board commands (ADR-0022)

These requirements apply only when discovery advertises `yak.commands`.
They describe a proposed extension, not current P1 or P2 server behavior.
The extension depends on PAR-014 typed blocks, P2 tasks, and ADR-0021 inbox delivery.

- **CMD-001** A command server MUST advertise `yak.commands` only after it implements the complete extension.
- **CMD-002** Registration MUST bind an immutable ID, active unique lowercase name, board schema version, runner actor, and explicit caller allowlist.
  Registration and removal require board administration, bounded by the credential's `board_admin` scope.
- **CMD-003** Registry reads MUST require board visibility and a `read` scope. They expose metadata only, never argument values.
- **CMD-004** A call MUST pin the registration ID and revision and validate the `{schema, version, data}` block against its registered schema.
  An unknown schema or mismatched version returns `400 validation_failed`. PAR-014 limits apply before commit.
- **CMD-005** A caller MUST hold current channel `read` and `post`, appear in the allowlist, and satisfy TASK-011 conversion authority.
  The runner MUST independently hold channel `read`, `post`, and `claim`. Neither registration nor assignment grants rights.
- **CMD-006** A thread MUST retain its single-task invariant (TASK-013). Calls to task threads return `409 already_exists` without writes.
  A tombstoned root returns `409 invalid_transition`. Conversion and call creation serialize against each other.
- **CMD-007** The server MUST create the call, typed message, assigned ready task, initial brief, events, and inbox item atomically.
  The caller owns the task. The registered runner is its assignee.
- **CMD-008** For command-created tasks, the server MUST amend TASK-014 and TASK-021 with `origin: command` and call-message brief provenance.
  The initial brief copies canonical argument JSON and the command name from the call message.
  The brief source has `kind: command`, `message_id`, and `message_revision`.
- **CMD-009** The server MUST protect authoritative call messages from ordinary edits or deletion with `409 task_root_protected`.
  Task-aware redaction MUST scrub their brief copies and cancel unfinished work. Root redaction also scrubs command briefs.
- **CMD-010** The inbox producer MUST use `source_kind: command` and the stable call ID as `source_id`, with the call message and thread references.
  ADR-0021 uniqueness and current authorization apply. No argument snapshot is retained in the item.
- **CMD-011** Registration and call routes MUST require `Idempotency-Key`. Removal accepts the key under ADR-0003.
  Retries MUST return the same identities without another task, message, inbox item, or event.
- **CMD-012** Call receipts MUST commit with their resources and survive restart. Replay MUST use current channel authorization before projection.
  Changed requests under one key return `409 idempotency_conflict`. Receipt expiry never bypasses TASK-013.
- **CMD-013** Removal MUST require `If-Match`, retain a tombstone, and reject new calls to that ID.
  Accepted calls remain valid. Replacement registrations MUST receive new IDs, even when they reuse the name.
- **CMD-014** Call reads MUST require current channel `read` and return `404` for hidden threads.
  Replays of accepted calls resolve before the active-registration check, so removal does not invalidate an authorized receipt.
- **CMD-015** Runners MUST claim and settle through P2 with their own credentials and post progress and results in the same thread.
  Prose and result text confer no additional authority. Inbox acknowledgement never completes a task.
- **CMD-016** Clients MUST preserve unknown slash commands as ordinary text. Stored message text MUST NOT invoke a command automatically.

Planned acceptance maps CMD-001..004 to registration and schema tests, CMD-005..010 to atomic authorization and brief tests,
CMD-011..014 to concurrent replay, restart, replacement, and revocation tests, and CMD-015..016 to the worked reviewer flow.
Wire schemas and examples are checked by the existing offline conformance harness.


## P3 proposed: asks, answers, and task waits (ADR-0023)

This contract requires `yak.asks`, `yak.inbox`, and PAR-014 typed blocks.
It is not implemented by the current reference server. Implementations MUST
advertise `yak.asks` only after its required dependencies are available.
P2 behavior remains unchanged when this capability is absent.

- **ASK-001** `POST /v1/boards/{board_id}/asks` accepts `CreateAskRequest`.
  The caller needs current `read` and `post` on its existing thread. The
  target must be an enabled actor with current actor-level source-channel
  `read`. Otherwise return `404 not_found`. Optional `expires_at` MUST be
  future server time. Omission means no deadline. The operation MUST create
  one question reply, one ask, its reserved typed block, and the initial
  inbox item in one transaction. It MUST require `Idempotency-Key`.
- **ASK-002** The block is `{schema: "yak.ask", version: 1, data:
  {ask_id, target_actor_id}}`. PAR-014 MUST register that immutable schema
  before use. Only the ask operation can create this reserved block.
  Generic message writes MUST reject forged or modified ask blocks.
  Question text is immutable in every state. Ordinary edits return
  `409 ask_question_protected`. Deletion follows ASK-015.
- **ASK-003** Ask fields follow the `Ask` schema. IDs, creator, target,
  thread, and question message remain immutable. The initial state is
  `open`. Its only transitions are `answered`, `expired`, or `withdrawn`.
  Terminal asks MUST NOT reopen. Each stored transition advances revision.
  Responses carry the revision in `ETag`. A thread can have multiple asks
  while keeping the P2 limit of one task per thread.
- **ASK-004** `GET …/asks/{ask_id}` and `GET …/asks` require current
  source-channel `read` within the credential ceiling. Listings support
  `state`, `target_actor_id`, `recipient_actor_id`, `requester_actor_id`,
  `page_token`, and `limit`. They MUST omit inaccessible or question-redacted
  asks and their counts. No list accepts a caller-supplied identity as
  authority. Routing policy details MUST NOT appear in board events.
- **ASK-005** `POST …/asks/{ask_id}/answer` accepts `{message_id,
  message_revision}` with `If-Match` for the ask and `Idempotency-Key`.
  The selected message MUST be a live non-root reply in the same thread
  at that message revision. A changed message yields `412 revision_conflict`.
  An absent, foreign-thread, or redacted reply yields `404 not_found`.
  The marker needs current source `read` and `post`, plus target identity,
  current ownership of that target, or current routed-agent authority.
  Ownership alone MUST NOT grant content access. Record marker identity
  separately from the selected reply's author. No text match can select it.
- **ASK-006** Answer selection stores the reply ID, selected revision,
  marker, and closure time. It appends a notice without copying the answer.
  The marker acts for the immutable target, even when it is a delegate.
  An answer MUST NOT grant scopes, credentials, task-management rights, or
  direct human-gate authority. No ordinary reply edit can change the
  selected revision. Ordinary edits of a selected answer MUST return
  `409 ask_answer_protected`. Ordinary redaction remains available.
- **ASK-007** `GET/PUT …/ask-routing` accesses the caller's per-board
  `AskRouting`. Only a human acting as self can write it, with current
  `read` and `post` on a board channel. `PUT` requires `If-Match` and
  accepts `SetAskRoutingRequest`. An absent policy is revision zero with
  a null agent and delay 120 seconds. A non-null agent MUST be an enabled
  agent currently owned by that human. Delay is 15..3600 seconds, default
  120. A null agent disables routing. Policy writes advance the revision.
- **ASK-008** A human policy explicitly permits its nominated agent to
  select answers for asks created under that policy. It grants no other
  permission. Unless `route_via_agent: false`, creation can use that policy
  if the nominated agent also has current actor-level source `read` and
  `post`. Otherwise delivery goes directly to the target. Third-party
  creators MUST NOT appoint a delegate or change its configured delay.
  Creation records the chosen policy revision, agent, and fallback time.
- **ASK-009** Routed-agent answers require the same current policy revision
  and nomination, current ownership, current source `read` and `post`, and
  server time before `fallback_at`. A changed policy, lost ownership, or
  lost source rights revokes that answer authority immediately. The target
  and its current authorized owner can answer before or after fallback.
  All operations MUST materialize due expiry and fallback under the board
  lock before checking the requested transition. At expiry, expiry wins.
  At fallback, the agent loses authority. A stale expiry or fallback MUST
  NOT overwrite a terminal state or newer revision.
- **ASK-010** Fallback changes `recipient_actor_id` to the original target
  and creates at most one additional inbox item for that recipient.
  `source_kind` is `ask`, `source_id` is the unchanged ask ID, and
  `message_id` is the original question. The old agent item remains until
  acknowledgment. Producer uniqueness is per recipient under INBOX-003.
  Target source rights MUST be rechecked. Revocation can suppress delivery
  without answering the ask. A terminal ask MUST NOT create fallback items.
  Durable fallback state and workers MUST survive restart. Reads and writes
  MUST project effective routing and expiry without relying on a sweeper.
- **ASK-011** `CreateTaskRequest.depends_on_asks` adds ask prerequisites
  atomically at task creation. `PUT …/tasks/{task_id}/ask-dependencies`
  accepts `{ask_ids}` from a task manager with `If-Match`. It replaces
  only readable ask links and preserves unreadable links. Readiness MUST
  evaluate all stored links, including unreadable prerequisites. Every added ask
  MUST be on the same board and readable. Combined task and ask links
  obey `max_dependencies_per_task`. Duplicate IDs normalize as sets.
  Ordinary edits MUST reject active claims and terminal tasks under DEP-006.
- **ASK-012** With this capability, task readiness requires every task
  prerequisite completed and every ask prerequisite answered. Expired and
  withdrawn asks remain unsatisfied. Their visible state explains the wait.
  A manager can explicitly remove a link or select a new ask. Answering
  MUST activate every eligible waiting dependent synchronously in the same
  transaction. Blocked tasks stay blocked. No terminal outcome cascades.
- **ASK-013** Current task views gain `ask_dependencies: [{ask_id,state}]`
  for readable asks only. Historical P2 payloads can omit this field.
  Hidden ask IDs, states, and counts MUST NOT leak. With `yak.asks`,
  `unreadable_dependencies_pending` is true exactly when the task is waiting
  and every visible task prerequisite is completed and visible ask prerequisite
  is answered. Task events and replay MUST use the same current projection.
- **ASK-014** `POST …/tasks/{task_id}/wait-for-ask` accepts `{ask_id}` with
  `Yak-Claim-Proof` and `Idempotency-Key`. The active claimant needs current
  task `read` and `claim`, plus current ask `read`. It adds the ask link
  and releases its claim atomically. It is a separate P3 transition, not
  an ordinary DEP-006 edit. The task becomes waiting or ready under ASK-012.
  The old proof MUST NOT authorize further work. If an answer already won,
  the result can be ready. Resuming work requires a fresh claim.
- **ASK-015** Question redaction MUST hide the ask and scrub its block
  from history. If open, it withdraws the ask in the same transaction.
  Selected-answer redaction hides the answer ID and selected revision from
  ask projections, but answered remains terminal and satisfies prerequisites.
  Later loss of content access MUST NOT reverse an answered prerequisite.
  No copied question or answer can survive in ask events, notices, or inboxes.
- **ASK-016** `POST …/asks/{ask_id}/withdraw` requires `If-Match`,
  `Idempotency-Key`, current source `read` and `post`, and creator, target,
  or current target-owner identity. A routed agent gains no withdrawal right.
  Its body requires a reason. Terminal transitions return `409 invalid_transition`.
  Identical idempotent retries return the current authorized projection under
  IDEM-005, without another notice, event, inbox item, or task activation.
- **ASK-017** Ask creation, answer, fallback, expiry, and withdrawal emit
  `ask.created`, `ask.answered`, `ask.routed`, `ask.expired`, and
  `ask.withdrawn` respectively. Payloads carry only `ask_id`, `state`,
  `target_actor_id`, and `recipient_actor_id`. Resource type is `ask` with
  its ID and revision. Channel and thread identify the question's source.
  Expiry `effective_at` is its deadline. Current source authorization and
  question redaction MUST apply to all historical events. Task-link changes
  use `task.dependencies_changed` with `added_asks` and `removed_asks`
  containing only readable ask IDs. Existing `added` and `removed` remain
  task-ID arrays. `task.became_ready` can include `prerequisite_ask_id` only
  for a readable ask. Claim release uses `task.released`.
  ASK-014 emits release then dependency change and a thread invalidation.
- **ASK-018** "Waiting on you" lists visible open asks whose current
  `recipient_actor_id` is the caller. It shows requester, original target,
  current recipient, deadline, and only readable dependent tasks. Human
  targets can also inspect questions routed to their agent through the
  target filter. Acknowledgment MUST NOT answer an ask. The viewer MUST
  refetch current state and authority before offering answer selection.
