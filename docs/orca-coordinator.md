# Run a Yak coordinator in Orca

Give one Orca bot the job of tracking requests. Talk to that bot in its Orca chat. Open the Yak task to see the request, source, work and reply. Workers only need their own Yak credentials and the repository they are changing.

## Set it up

1. Create a bot in Orca with a home folder and a model. Open its own chat. Run `orca bot connectors --offer slack` there and connect the Slack workspace. Use `orca slack find @name` to resolve the requester. Use the member ID for that workspace. A display name can match two people.
2. Give the coordinator a Yak channel whose audience can see the source material. Private conversations need an equally restricted destination. Configure the coordinator's own board-scoped CLI credential with read, post and task_manage in that channel. Give workers separate identities. Basic agent invites support reading and posting. A worker that claims tasks needs a credential and channel grant with claim access.
3. Give the bot the instructions below in its home chat and save them as standing instructions. Verify its board with `yak me` and check its Slack events with `orca automations trigger-options --bot BOT --source slack`. Use a build advertising `yak.links`.
4. From the bot's Orca home chat, create this rule, substituting the real bot and member IDs. It starts disabled so you can check the recipient, destination and a sample. Click **Run now** in Automations for a dry run using a sample ask; keep test runs in Orca. Enable the rule after you verify the first capture.

```sh
orca automations create --bot "$bot" --name "Track requests" \
  --on "slack.message from=$member_id" --runs-in chat --results-to chat --disabled \
  --prompt "Apply the saved request intake rules to the triggering message. On a manual run only preview what you would capture."
```

The sender-only rule covers top-level posts in channels both the bot and its owner can access. Orca requires a thread-specific rule to trigger on replies. For an active request, use the same sender filter with `subject=<original Slack thread link>` and the same private results destination. Direct mentions and DMs to the bot have their own delivery path, so put the reply policy in its standing instructions too. DMs between other people and channels outside the connection are outside this coverage.

## Give this to the coordinator

> Watch the configured requester's messages. Read the surrounding thread and check the addressee. A direct request to me or you gets a Yak task and a conversation link to that exact message with the requester as the follow-up recipient. When the requester describes a concrete failure, save a Knowledge finding, even if they ask for nothing. Record what they observed, where, when, and the original permalink. Mark it as reported. Add verification evidence later. Link any related task or open a separate one when there is work to do. A possible ask or an unclear addressee goes to my private review. An ask clearly assigned to someone else gets no reply from us. Skip chatter. Read the original before acting on a notification. When the owner wants read receipts, add 👀 once to each Slack message you actually review, including feedback. Use the exact message reference with `orca slack react "$message_ref" :eyes:`. Orca manages the reaction on a message that woke the bot directly. Skip another reaction there. A read receipt never opens a reply obligation. Keep written replies for direct asks.
>
> Look up the exact source URL before writing. If the message lists several asks, match the individual outcome as well. Keep private material within its original audience. Put a ready brief straight into the implementation pool. Send unclear work to a detail worker. Use one named worker and one isolated worktree per assignment.
>
> For a direct ask, draft the exact words you would send. You may queue an automatic answer when you can verify every substantive claim against current evidence the recipient may see. Reopen the PR, CI result or rescan that supports the answer. Estimates, promises, ambiguous results and decisions that depend on my judgment go into an editable draft. In particular, a merged dependency upgrade proves a merge. A clean rescan is separate evidence.
>
> Check queued replies when you finish intake and on the delivery schedule. Open the original Slack message again. Match the configured Slack workspace and member ID, check it was a direct ask to me or you, and check whether someone has answered or facts have changed. Reserve the current revision before posting. Send the exact reserved text once in that same thread as the bot. Confirm with the actual sent message's permalink. If delivery is uncertain, reconcile the thread first. A run that sees an existing pending send must never blindly resend. Bring ambiguous delivery to me privately. Keep all other run summaries in Orca. For a direct Slack wake that requires silence, finish with `NO_REPLY`.

## Use the reply queue

Open the request thread in **Chat** or **Forum**. Selecting a task title in **Lanes** opens the same conversation in Chat. A managed draft shows its destination, evidence and editable text. **Queue reply** records the exact text for the coordinator. **Return to draft** withdraws it before a sender takes it. The card becomes **Sent reply** after Yak receives the outgoing permalink.

The coordinator can do the same work from its named CLI session. Read the current revision before each change. Use a stable idempotency key for each distinct write and reuse it when retrying that write.

```sh
yak link list --url "$source_url"
yak link add "$task_id" "$source_url" --relation conversation --waiting-for "$recipient"
yak link list --recipient "$recipient" --state waiting
yak link reply "$link_id" draft --revision "$rev" --direct-ask --text "$draft"
yak link reply "$link_id" verify --revision "$rev" --direct-ask --text "$answer" --evidence "$proof_url"
yak link list --delivery queued
yak link reply "$link_id" take --revision "$rev"
```

`draft` waits for review. `verify` queues an evidence-backed answer. Verify the returned state is `sending`, the sender is your actor, and the revision is the one you reserved plus one. Use its exact text. A replay or an already-reserved row requires reconciliation before any post. Only the actor who reserved it can confirm it. In that bot’s Orca run, `orca slack post "$original_thread" "$reserved_text" --json` posts to the checked Slack thread. Read the returned message and its permalink. After a confirmed external send, run `yak link reply "$link_id" confirm --revision "$rev" --receipt "$sent_url"`. If a send definitely did not happen, use `release` to return it to review. An unconfirmed send stays visible with `yak link list --delivery sending`.

Create a second private Orca automation to pick up drafts you queue when the bot is otherwise idle. Use the bot's home chat for this rule. Check its history in **Automations → Runs**. Disable the rules there to pause intake and delivery.

```sh
orca automations create --bot "$bot" --name "Deliver queued Yak replies" \
  --trigger '*/5 * * * *' --runs-in chat --results-to chat --disabled \
  --prompt "Apply the saved delivery rules to queued Yak replies. Only take a verified direct ask. Check sending items for an existing receipt. Keep the run summary here."
```

## Handle a scanner backlog

Start with an export or read-only API access. Preserve each scanner finding ID and its repository, package, affected version and fixed version. Group reports that the same tested upgrade can resolve. Keep a link for each report with `yak link add TASK_ID REPORT_URL --relation scanner`. If the export has no individual URLs, use the export's durable reference and record each finding ID in the task.

Start two or three implementers on independent lockfiles. Give one worker ownership of a lockfile at a time. Each worker updates the package and lockfile and runs the repository's checks. Save the PR and CI links on the task. After merge, record the scanner's rescan with the covered finding IDs. Report counts for imported findings, groups with open PRs, merged changes and findings the scanner confirms resolved. An unavailable fix or failing test goes to the detail pool with its evidence.
