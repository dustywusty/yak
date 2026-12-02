import { h } from './skin-kit.js';
import { readReferences } from './knowledge-input.js';
import { knowledgeHref } from './knowledge-route.js';
import { approvalRecord, isGateApprovalEvent, taskIntent } from './operator.js';
const enc = encodeURIComponent;
const button = (text, click) => h('button', { type: 'button', onclick: click }, text);
const disclosure = (label, ...nodes) => h('details', {}, h('summary', {}, label), ...nodes);
const field = (label, node) => h('label', {}, label, node);

export function messageMentions(text, actors) {
  return Array.from(actors).filter((a) => {
    const handle = a.handle.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    return new RegExp(`(?:^|[^A-Za-z0-9_])@${handle}(?![A-Za-z0-9_-])`).test(text);
  }).map((a) => a.id);
}

// A shared, explicit workspace keeps the source skins and their lifecycle intact.
// Draft nodes survive live store redraws, navigation and conflict refreshes.
export function createOperatorUI({ session, read, route }) {
  let composeTarget, local, panel, review, destination, selectors, content, status, current, opener, refresh, sequence = 0;
  const drafts = new Map();
  const draftEdits = new WeakMap();
  const chatFields = new WeakMap();
  const receipts = h('div', { class: 'op-receipts' });
  const selectedReceipt = h('div', { class: 'op-receipts' });
  // Keep its place in the persistent receipt list while the selected task shows it.
  const receiptPosition = document.createComment('selected receipt');
  function returnReceipt() {
    if (selectedReceipt.firstChild) receiptPosition.replaceWith(selectedReceipt.firstChild);
    selectedReceipt.remove();
  }
  const guards = new WeakMap();
  const valid = (snapshot, version) => current === snapshot && sequence === version && snapshot?.generation === session.generation && session.active && !session.ending;
  function dismissConfirmations() { document.querySelectorAll('.op-confirm').forEach((d) => { d.close(); d.remove(); }); }
  function writeButton(text, click) {
    const snapshot = current, version = sequence, guard = () => valid(snapshot, version) && (!local || b.isConnected);
    const b = button(text, (...args) => { if (guard()) return click(...args); });
    guards.set(b, guard); b.dataset.opWrite = 'true';
    b.disabled = session.pending.size > 0 || session.ending; return b;
  }
  function say(text) { if (status) status.textContent = text; }
  function close() {
    sequence++; dismissConfirmations(); returnReceipt(); panel?.remove(); panel = null; current = null;
    if (opener) (opener.isConnected && opener !== document.body ? opener : document.querySelector('#operator-tools'))?.focus();
    opener = null;
  }
  async function all(path, key, params = {}) {
    const out = []; let page_token;
    do { const p = await read('GET', path, { ...params, page_token, limit: 200 }); out.push(...(p[key] || [])); page_token = p.next_page_token; } while (page_token);
    return out;
  }
  function actor(id, actors = current?.actors || []) {
    const a = actors.find((a) => a.id === id);
    return a ? `@${a.handle} (${a.kind})` : id ? `${id.slice(0, 16)} (unknown)` : 'none';
  }
  function provenance(m) { return `${actor(m.author_actor_id || m.actor_id)}${m.on_behalf_of_actor_id ? ` for ${actor(m.on_behalf_of_actor_id)}` : ''}`; }
  function draft(label, kind = 'textarea') {
    return destinationDraft(current.B, current.channel, current.thread?.id, label, kind);
  }
  function destinationDraft(boardPath, channel, threadId, label, kind) {
    const key = JSON.stringify([boardPath, channel, threadId || null, label]);
    if (!drafts.has(key)) {
      const node = h(kind, { 'aria-label': label });
      draftEdits.set(node, 0);
      node.addEventListener('input', () => draftEdits.set(node, draftEdits.get(node) + 1));
      drafts.set(key, node);
    }
    return drafts.get(key);
  }
  // The room and guarded editor edit one in-memory draft for this exact destination.
  // Separate DOM nodes keep a live room redraw from moving the focused dialog field.
  function messageDraft(board, channel, threadId) {
    const B = `/v1/boards/${enc(board)}`;
    return destinationDraft(B, channel, threadId, `Message ${B} ${threadId || channel}`, 'textarea');
  }
  function chatDraft(board, channel, threadId) {
    const source = messageDraft(board, channel, threadId);
    if (!chatFields.has(source)) {
      const hint = threadId ? 'Write a reply…' : `Write a message for #${channel}…`;
      const input = h('textarea', { rows: 2, 'data-control': 'chat-draft', 'aria-label': hint, placeholder: hint });
      input.addEventListener('input', () => {
        source.value = input.value;
        source.dispatchEvent(new Event('input'));
      });
      source.addEventListener('input', () => {
        if (input.value !== source.value) input.value = source.value;
      });
      chatFields.set(source, input);
    }
    return chatFields.get(source);
  }
  function submittedChatDraft(board, channel, threadId) { return submittedDrafts(messageDraft(board, channel, threadId)); }
  function submittedDrafts(...nodes) {
    const sent = nodes.map((node) => ({ node, value: node.value, edits: draftEdits.get(node) }));
    return () => {
      for (const { node, value, edits } of sent) {
        if (node.value === value && draftEdits.get(node) === edits) {
          node.value = '';
          const mirror = chatFields.get(node);
          if (mirror) mirror.value = '';
        }
      }
    };
  }
  function rights(cap) { return session.me.credential.scopes.includes('read') && current.permissions.includes('read') && current.permissions.includes(cap) && session.me.credential.scopes.includes(cap); }
  function manager(t) { return rights('task_admin') || (t.owner_actor_id === session.me.actor.id && rights('task_manage')); }
  async function refreshTask() {
    if (!current?.task) return;
    const snapshot = current, version = sequence;
    const task = await read('GET', `${snapshot.B}/tasks/${enc(snapshot.task.id)}`);
    if (!valid(snapshot, version)) return;
    const th = await read('GET', `${snapshot.B}/threads/${enc(task.thread_id)}`);
    if (!valid(snapshot, version)) throw new Error('View changed. Review the task again.');
    return { task, thread: th.thread };
  }
  function conflictFacts(task) {
    return { state: task.state, assignee: task.assignee_actor_id ?? null, claim: task.current_claim?.actor_id ?? null,
      brief_revision: task.brief_revision, revision: task.revision, direct_action_required: task.direct_action_required };
  }
  async function showConflict(box, intent, source, snapshot, version, error) {
    const here = () => valid(snapshot, version);
    box.classList.add('op-conflict');
    box.replaceChildren('Request rejected. Return to the original destination to review its current state.');
    if (!here()) return;
    if (source.isConnected) source.after(box);
    const before = intent.task && conflictFacts(intent.task);
    const place = intent.task?.title || snapshot.thread?.title || snapshot.channel;
    const heading = h('strong', {}, `${source.textContent} rejected · ${place}`);
    const facts = h('div', {}, before ? 'Reading updated task…' : 'Review the current destination before trying again.');
    const inspect = button(before ? 'Review updated task' : 'Review current destination', () => {
      if (here()) loadChannel(snapshot.channel, snapshot.thread?.id);
    });
    const request = intent.steps[0];
    const details = { status: error.status, method: request.method, path: request.path };
    const technical = h('pre', {});
    box.replaceChildren(heading, facts, inspect, disclosure('Request details', technical));
    const reported = error.problem?.current_state ?? error.problem?.state;
    const rejectionState = error.status === 409 && typeof reported === 'string' && reported;
    if (rejectionState) heading.after(h('p', {}, `State at rejection: ${reported}`));
    technical.textContent = JSON.stringify(details, null, 2);
    if (!before) return;
    try {
      const updated = await refreshTask();
      if (!here()) return;
      const after = conflictFacts(updated.task);
      const who = (id) => snapshot.actors.find((a) => a.id === id)?.handle;
      const person = (id, empty) => !id ? empty : who(id) ? `@${who(id)}` : 'Unknown actor';
      const changes = [];
      const compare = (name, old, now, format = String) => {
        if (old !== now) changes.push(h('li', {}, `${name}: ${format(old)} → ${format(now)}`));
      };
      compare('Assignee', before.assignee, after.assignee, (id) => person(id, 'Unassigned'));
      compare('State', before.state, after.state);
      compare('Approval required', before.direct_action_required, after.direct_action_required, (v) => v === true ? 'Yes' : v === false ? 'No' : 'Unknown');
      compare('Gate label', intent.labels?.gate, updated.thread.labels?.gate, (v) => v ?? 'No label');
      compare('Gate reason', intent.task.block?.reason, updated.task.block?.reason, (v) => v ?? 'No reason');
      compare('Claim holder', before.claim, after.claim, (id) => person(id, 'Unclaimed'));
      compare('Brief revision', before.brief_revision, after.brief_revision);
      facts.replaceChildren(changes.length ? h('ul', {}, changes) : 'The reviewed task facts are unchanged.');
      if (rejectionState) facts.prepend(h('p', {}, `State on reread: ${after.state}`));
      technical.textContent = JSON.stringify({ ...details, before, current: after, previous_labels: intent.labels, current_labels: updated.thread.labels }, null, 2);
    } catch {
      if (here()) facts.textContent = 'The updated task could not be read. Review it again before acting.';
    }
  }
  function pendingButtons(i, source, done) {
    const snapshot = current, version = sequence;
    // The receipt survives navigation. Refresh only its own destination.
    const refreshApprovedTask = (partialReceipt) => {
      if (i.kind === 'approve' && current?.B === snapshot.B &&
          current.channel === snapshot.channel && current.threadId === snapshot.threadId && !session.ending)
        return loadChannel(snapshot.channel, snapshot.threadId, '', partialReceipt);
    };
    source.disabled = true;
    const box = h('div', { class: 'op-pending', role: 'status' }); receipts.append(box);
    const execute = async () => {
      // A receipt owns an existing intent, independently of the visible view.
      if (!session.active || session.ending || i.generation !== session.generation || i.busy || i.done) return;
      if (!session.pending.has(i) && (!i.continuation || session.pending.size)) return;
      const startingStep = i.index;
      box.replaceChildren('Sending…');
      try {
        const result = await session.perform(i, { requeue: true });
        if (!session.active || session.ending || i.generation !== session.generation || !i.done) return;
        box.replaceChildren('Saved.');
        if (['finding', 'references'].includes(i.kind) && result?.thread_id) {
          const board = result.board_id;
          box.append(' ', h('a', { href: knowledgeHref(board, { finding: result.thread_id }), onclick: close }, 'Open saved finding'));
          window.dispatchEvent(new CustomEvent('yak-knowledge-saved', { detail: { board } }));
        }
        if (valid(snapshot, version)) { source.disabled = false; done?.(); await loadChannel(snapshot.channel, snapshot.thread?.id); }
        else {
          // These callbacks clear only the submitted values, even if their editor was reopened.
          if (i.kind === 'finding' || i.kind === 'references') done?.();
          await refreshApprovedTask();
        }
      } catch (e) {
        if (!session.active || session.ending || i.generation !== session.generation) return;
        const cosmetic = i.index > 0;
        if (!cosmetic && [409, 412].includes(e.status)) {
          session.pending.delete(i); source.disabled = false;
          await showConflict(box, i, source, snapshot, version, e);
          return;
        }
        const message = e.status === 404 ? 'Item gone or hidden.' : `${e.problem?.code || 'Request failed'}: ${e.problem?.reason || e.message}${e.problem?.current_state || e.problem?.state ? `; state ${e.problem.current_state || e.problem.state}` : ''}`;
        box.replaceChildren(cosmetic ? `${i.kind === 'approve' ? 'Approved; label not updated' : 'Reply posted; label not updated'}. ${message}` : message);
        box.append(h('p', {}, `Pending destination: ${i.steps[i.index].method} ${i.steps[i.index].path}. Retry sends the original values.`));
        const ambiguous = [0, 502, 503].includes(e.status);
        if (cosmetic || ambiguous) box.append(button(cosmetic ? 'Retry label only' : 'Retry same intent', execute));
        else {
          session.pending.delete(i); source.disabled = false;
        }
        if (cosmetic && startingStep === 0) await refreshApprovedTask(box);
      }
    };
    execute();
  }
  function send(source, spec, done) { if (!guards.get(source)?.()) return; if (source.disabled || session.pending.size) { say('Resolve the pending intent before starting another write.'); return; } pendingButtons(session.intent(spec), source, done); }
  function confirmation(name, details, spec, source, done) {
    if (!guards.get(source)?.()) return;
    if (source.disabled || session.pending.size) { say('Resolve the pending intent before starting another write.'); return; }
    const prior = document.activeElement;
    const cancel = button('Cancel', () => dialog.close());
    const confirm = button(name, () => { dialog.close(); send(source, spec, done); });
    const dialog = h('dialog', { class: 'op-confirm', 'aria-label': name }, h('h2', {}, name), h('pre', {}, details), cancel, confirm);
    dialog.addEventListener('keydown', (e) => { e.stopPropagation(); if (e.key === 'Enter' && !e.target.closest('button')) { e.preventDefault(); e.stopPropagation(); } });
    dialog.addEventListener('close', () => { dialog.remove(); prior?.focus(); });
    document.body.append(dialog); dialog.showModal(); cancel.focus();
  }
  async function confirmTask(kind, name, source, values = {}) {
    const snapshot = current, version = sequence;
    if (!guards.get(source)?.()) return;
    try {
      const refreshed = await refreshTask(); if (!refreshed || !valid(snapshot, version)) return;
      const { task: t, thread } = refreshed;
      // Recheck current eligibility, rather than using a stale enabled button.
      if (['approve', 'changes'].includes(kind) && (t.state !== 'blocked' || t.direct_action_required !== true)) {
        if (document.activeElement === source) status.focus();
        await loadChannel(snapshot.channel, snapshot.threadId, 'This task is no longer a gate.');
        return;
      }
      if (['approve', 'flag', 'assign'].includes(kind) && !manager(t)) throw new Error('Manager permission is required.');
      if (kind === 'changes' && !values.note?.trim()) throw new Error('Describe the requested changes.');
      if (kind === 'claim' && (t.state !== 'ready' || (t.assignee_actor_id && t.assignee_actor_id !== session.me.actor.id))) throw new Error('This task is not eligible to claim.');
      const next = ({ approve: 'ready or waiting (prerequisites decide)', claim: 'claimed', release: 'ready' })[kind] || t.state;
      const extra = kind === 'flag' ? `\nNeeds my approval: ${t.direct_action_required} → ${values.value}` : kind === 'assign' ? `\nNew assignee: ${actor(values.assignee)}` : ['approve', 'changes'].includes(kind) ? `\nGate reason: ${t.block?.reason || ''}\nNote: ${values.note || ''}` : '';
      const details = `Acting as ${actor(session.me.actor.id)}\nTask: ${t.title}\nChannel: ${t.channel_path}\nState: ${t.state} → ${next}\nAssignee: ${actor(t.assignee_actor_id)}\nClaim holder: ${actor(t.current_claim?.actor_id)}\nRevision: ${t.revision}; brief: ${t.brief_revision}${extra}`;
      const spec = taskIntent(kind, snapshot.B, t, { ...values, root: thread.root_message_id }); spec.labels = structuredClone(thread.labels || {});
      confirmation(name, details, spec, source);
    } catch (e) { if (valid(snapshot, version)) say(e.status === 404 ? 'Item gone or hidden.' : e.message); }
  }
  function action(name, kind, values) { const b = writeButton(name, () => { const v = typeof values === 'function' ? values() : values; confirmTask(kind, kind === 'claim' ? 'Claim' : kind === 'assign' ? `Assign to @${session.me.actor.handle}` : name, b, v); }); return b; }
  function taskControls(t, out) {
    const view = current;
    const path = `${view.B}/tasks/${enc(t.id)}`;
    const lease = session.claims.get(path);
    if (lease) out.append(h('p', { class: 'op-lease', 'data-task-path': path }, 'You hold this claim in this tab; renewing while the tab is open.'));
    else if (t.current_claim?.actor_id === session.me.actor.id) out.append(h('p', {}, 'Your claim belongs to another session or a reload lost its proof. It will lapse; this tab cannot release it.'));
    if (rights('claim') && session.server.capabilities?.includes('yak.tasks.claims') && t.state === 'ready' && (!t.assignee_actor_id || t.assignee_actor_id === session.me.actor.id)) out.append(action('Work on this now (while this tab is open)', 'claim', { lease: Math.min(300, session.server.limits?.claim_lease_max_seconds || 300) }));
    if (lease) out.append(action('Release', 'release'));
    if (manager(t)) {
      if (!t.current_claim) {
        out.append(action('Assign to myself', 'assign', { assignee: session.me.actor.id }));
        const select = h('select', { 'aria-label': 'New assignee' }, h('option', { value: '' }, 'Unassigned'), view.actors.map((a) => h('option', { value: a.id, selected: a.id === t.assignee_actor_id }, `@${a.handle} (${a.kind})`)));
        const assign = writeButton('Assign / unassign', () => confirmTask('assign', select.value ? `Assign to ${actor(select.value)}` : 'Unassign', assign, { assignee: select.value || null }));
        out.append(field('New assignee', select), assign, h('p', {}, 'Assignment is suitable for work longer than this tab session.'));
      }
      if (typeof t.direct_action_required === 'boolean') out.append(action(t.direct_action_required ? 'Remove approval requirement' : 'Require my approval', 'flag', { value: !t.direct_action_required }));
    }
    return out;
  }
  function gateControls(t, out) {
    const labels = rights('label') && session.server.capabilities?.includes('yak.labels');
    const approve = labels && manager(t);
    const changes = labels && rights('post');
    out.append(h('p', {}, `Gate reason: ${t.block?.reason || 'Unavailable'}`));
    if (approve || changes) {
      const note = draft(`Gate note ${t.id}`);
      out.append(field(approve && changes ? 'Approval note or requested changes' : approve ? 'Approval note' : 'Requested changes', note));
      if (approve) out.append(action('Approve and unblock', 'approve', () => ({ note: note.value })));
      if (changes) out.append(action('Request changes', 'changes', () => ({ note: note.value })));
    } else out.append(h('p', {}, 'Your permissions do not allow a gate decision here.'));
  }
  function gateLabel(t, out) {
    const view = current;
    if (!t.direct_action_required && view.thread.labels?.gate) out.append(h('p', {}, 'label only; not a gate'));
    else if (t.state === 'blocked' && view.thread.labels?.gate === 'approved') out.append(h('p', {}, 'label says approved; task is still blocked'));
  }
  async function timeline(t, target, version) {
    const snapshot = current;
    let cursor, events = [], caught = false;
    try {
      while (!caught) {
        const p = await read('GET', `${snapshot.B}/events`, { thread_id: t.thread_id, ...(cursor ? { cursor } : { from: 'earliest' }), limit: 200 });
        events.push(...p.events); cursor = p.next_cursor; caught = p.caught_up;
        if (!valid(snapshot, version) || !panel) return;
      }
      const approval = approvalRecord(events, snapshot.actors, t.id);
      target.replaceChildren(h('h3', {}, 'Task event history'), h('p', {}, approval && t.state !== 'blocked' ? `Approved by ${provenance(approval)} at ${approval.recorded_at}; ${approval.payload.reason}; credential ${approval.credential_id}` : 'not approved'));
      for (const e of events.filter((e) => e.type.startsWith('task.'))) target.append(h('p', {}, `${e.type} · ${provenance(e)} · ${e.recorded_at} · ${e.payload.reason || ''} · credential ${e.credential_id || 'unknown'}${e.type === 'task.unblocked' && !isGateApprovalEvent(e, snapshot.actors) ? `; unblocked by ${provenance(e)}, not a person's approval` : ''}${e.run_id?.startsWith('operator/') ? ' · operator client (unverified)' : ''}`));
    } catch (e) { if (valid(snapshot, version)) target.textContent = `Approval history unavailable; no approval inferred. ${e.status === 404 ? 'Item gone or hidden.' : e.message}`; }
  }
  function messageRights(m) {
    if (m.deleted) return {};
    return {
      edit: rights('post') && m.author_actor_id === session.me.actor.id && !m.on_behalf_of_actor_id && !(m.is_root && current.thread?.task_id),
      label: rights('label') && session.server.capabilities?.includes('yak.labels'),
      react: rights('react') && session.server.capabilities?.includes('yak.reactions'),
    };
  }
  function messageControls(m, compact = false) {
    const view = current, allowed = messageRights(m);
    const box = h('article', { class: 'op-message' }, h('p', {}, `${provenance(m)} · ${m.created_at}`), h('pre', {}, m.text || '(deleted)'));
    function controls(label, ...nodes) {
      if (compact) {
        const group = disclosure(label, ...nodes);
        group.name = 'op-message-action';
        box.append(group);
      } else box.append(...nodes);
    }
    if (allowed.edit) {
      const edit = draft(`Edit ${m.id}`); if (!edit.dataset.loaded) { edit.value = m.text; edit.dataset.loaded = 'true'; }
      const save = writeButton('Save edit', () => send(save, { steps: [{ method: 'PATCH', path: `${view.B}/messages/${enc(m.id)}`, body: { text: edit.value }, headers: { 'If-Match': `"${m.revision}"` } }] }));
      controls('Edit message', field('Edit your message', edit), save);
    }
    if (allowed.label) {
      const key = draft(`Label key ${m.id}`, 'input'), val = draft(`Label value ${m.id}`, 'input');
      const label = (op) => {
        const k = key.value.trim().toLowerCase();
        if (!/^[a-z0-9][a-z0-9._-]{0,63}$/.test(k) || k === 'gate' || /^(yak|abby)\./.test(k)) { say('Choose an ordinary label key. Gate changes use the confirmed gate actions.'); return; }
        const old = m.labels?.[k];
        const b = op === 'set' ? set : remove;
        send(b, { steps: [{ method: 'PATCH', path: `${view.B}/messages/${enc(m.id)}/labels`, body: { operations: [{ op, key: k, ...(op === 'set' ? { value: val.value } : {}), expect: old === undefined ? { absent: true } : { value: old } }] } }] });
      };
      const set = writeButton('Set label', () => label('set')), remove = writeButton('Remove label', () => label('unset'));
      controls('Labels', field('Label key', key), field('Label value', val), set, remove);
    }
    if (allowed.react) {
      const key = draft(`Reaction ${m.id}`, 'input');
      const buttons = ['PUT', 'DELETE'].map((method) => {
        const b = writeButton(method === 'PUT' ? 'React' : 'Remove reaction', () => {
          if (key.value.trim()) send(b, { steps: [{ method, path: `${view.B}/messages/${enc(m.id)}/reactions/${enc(key.value.trim())}`, body: method === 'PUT' ? {} : null }] });
        });
        return b;
      });
      controls('Reactions', field('Reaction key', key), ...buttons);
    }
    return box;
  }
  function messageForm(text) {
    const view = current, isReply = !!view.thread;
    const title = draft(`Title ${view.B} ${view.channel}`, 'input');
    const submit = writeButton(isReply ? 'Send reply' : 'Start thread', () => {
      if (!isReply && !title.value.trim()) { say('Enter a thread title.'); title.focus(); return; }
      if (!text.value.trim()) { say('Enter a message.'); text.focus(); return; }
      const mentions = messageMentions(text.value, view.actors);
      const clear = submittedDrafts(...(isReply ? [text] : [text, title]));
      const path = isReply ? `${view.B}/threads/${enc(view.thread.id)}/messages` : `${view.B}/threads`;
      send(submit, { steps: [{ method: 'POST', path, body: { text: text.value, mentions, ...(!isReply ? { channel: view.channel, title: title.value } : {}) } }] }, clear);
    });
    const shared = !local && canCreateTask() && composeTarget !== 'thread';
    return [h('h3', {}, isReply ? 'Reply' : 'New thread'), ...(!isReply ? [field('Title', title)] : []),
      field(shared ? 'Message or task brief' : 'Message', text), submit];
  }
  function canCreateTask() { return rights('post') && rights('task_manage') && session.server.capabilities?.includes('yak.tasks'); }
  function taskForm(brief, showBrief) {
    const view = current;
    const title = draft(`Task title ${view.B} ${view.channel}`, 'input'), gate = draft(`Needs my approval ${view.B} ${view.channel}`, 'input');
    gate.type = 'checkbox';
    const assignee = h('select', { 'aria-label': 'Task assignee' }, h('option', { value: '' }, 'Unassigned'), view.actors.map((a) => h('option', { value: a.id }, `@${a.handle}`)));
    const create = writeButton('Create task', () => {
      if (!title.value.trim()) { say('Enter a task title.'); title.focus(); return; }
      if (!brief.value.trim()) { say('Enter a brief describing the task.'); brief.focus(); return; }
      const values = { title: title.value, text: brief.value, channel: view.channel, gate: gate.checked, assignee: assignee.value || null };
      const clear = submittedDrafts(title, brief);
      confirmation('Create task', `Acting as ${actor(session.me.actor.id)}\nChannel: ${values.channel}\nTitle: ${values.title}\nAssignee: ${actor(values.assignee)}\nNeeds my approval: ${values.gate}\nText: ${values.text}`, taskIntent('create', view.B, null, values), create, clear);
    });
    return [h('h3', {}, 'New task'), field('Task title', title), ...(showBrief ? [field('Task brief', brief)] : []),
      field('Task assignee', assignee), field('Needs my approval', gate), create];
  }
  function composer() {
    const view = current;
    if (!rights('post')) return h('p', {}, 'Read-only here: post permission is missing.');
    const text = messageDraft(view.board, view.channel, view.thread?.id);
    if (local) return h('section', {}, composeTarget === 'task' ? taskForm(draft('Task brief'), true) : messageForm(text));
    const taskOnly = !view.thread && composeTarget === 'task' && canCreateTask();
    return h('section', {}, !taskOnly && messageForm(text),
      canCreateTask() && (view.thread || composeTarget !== 'thread') && taskForm(text, taskOnly));
  }
  function findingComposer(addOnly) {
    const view = current;
    if (!rights('post')) return h('p', {}, 'Posting permission is required in this channel.');
    if (addOnly && view.thread?.labels?.kind !== 'knowledge') return h('p', {}, 'Finding unavailable.');
    const title = draft('Finding title', 'input'), summary = draft('Summary');
    const tags = draft('Tags', 'input'), refs = draft('References');
    refs.placeholder = 'https://…';
    tags.placeholder = 'release, storage';
    const save = writeButton(addOnly ? 'Save references' : 'Save finding', async () => {
      if (!addOnly && !title.value.trim()) { say('Enter a finding title.'); title.focus(); return; }
      if (!addOnly && !summary.value.trim()) { say('Enter a summary.'); summary.focus(); return; }
      const topics = [...new Set(tags.value.trim().toLowerCase().split(/[,\s]+/).filter(Boolean))];
      if (!addOnly && topics.some(tag => !/^[a-z0-9][a-z0-9_-]{0,59}$/.test(tag))) {
        say('Use letters, numbers, hyphens or underscores for each tag.'); tags.focus(); return;
      }
      const fields = addOnly ? [refs] : [title, summary, tags, refs];
      const clear = submittedDrafts(...fields);
      const body = addOnly ? {} : { channel: view.channel, title: title.value.trim(), summary: summary.value, tags: topics };
      try {
        body.links = await readReferences(refs.value, view.board, async id => {
          const { thread } = await read('GET', view.B + '/threads/' + enc(id));
          return thread.task_id;
        });
        if (!guards.get(save)?.()) return;
        if (addOnly && !body.links.length) { say('Enter at least one reference.'); refs.focus(); return; }
        const path = view.B + '/knowledge' + (addOnly ? '/' + enc(view.thread.id) + '/links' : '');
        send(save, { kind: addOnly ? 'references' : 'finding', steps: [{ method: 'POST', path, body }] }, clear);
      } catch (e) { if (guards.get(save)?.()) { say(e.message); refs.focus(); } }
    });
    return h('section', { class: 'op-finding' }, h('h3', {}, addOnly ? 'Add references' : 'New finding'),
      addOnly && h('p', {}, view.thread.title),
      !addOnly && [field('Finding title', title), field('Summary', summary), field('Tags', tags)],
      field('References', refs), h('p', { class: 'muted' }, 'One reference per line. Paste a board link, web URL, #channel or a reference such as task:task_id.'),
      save);
  }
  function inviteInstructions(channel) {
    // Quote both user-supplied values as literal shell arguments.
    const quote = value => "'" + value.replaceAll("'", "'\\''") + "'";
    const command = `yak --profile local --board ${quote(current.board)} invite create --channel ${quote(channel)} --out "$HOME/yak-invite.json"`;
    return h('section', {}, h('h3', {}, 'Invite an agent'),
      h('p', {}, `Run this in your local owner terminal to invite one agent to #${channel}.`),
      h('pre', {}, h('code', {}, command)),
      h('p', {}, 'Give the file privately to the agent. The agent chooses a name when it joins.'));
  }
  function messageMaintenance(messages) {
    const options = messages.map(m => h('option', { value: m.id }, `${provenance(m)} · ${(m.text || '').slice(0, 80)}`));
    const selected = h('div');
    const select = h('select', { 'aria-label': 'Message to manage', onchange: () => {
      selected.replaceChildren(messageControls(messages[select.selectedIndex], true));
    } }, ...options);
    selected.append(messageControls(messages[0], true));
    return h('section', {}, h('h3', {}, 'Manage messages'), messages.length > 1 && field('Message', select), selected);
  }
  function localActions(view, version, messages, knowledgeOnly) {
    const { channel, task, thread } = view;
    const caps = session.server.capabilities || [];
    const eligible = messages.filter(m => Object.values(messageRights(m)).some(Boolean));
    const settings = task && taskControls(task, h('section', {}, h('h3', {}, 'Task settings')));
    const choices = new Map();
    if (rights('post')) {
      choices.set(thread ? 'reply' : 'thread', [thread ? 'Reply' : 'New thread', composer]);
      if (canCreateTask()) choices.set('task', ['New task', composer]);
      if (caps.includes('yak.knowledge')) {
        if (thread?.labels?.kind === 'knowledge') choices.set('references', ['Add references', () => findingComposer(true)]);
        else choices.set('finding', ['New finding', () => findingComposer(false)]);
      }
    }
    if (settings?.childElementCount > 1) choices.set('settings', ['Task settings', () => settings]);
    if (task) choices.set('history', ['Task history', () => {
      const history = h('section', {}, 'Reading task history…');
      timeline(task, history, version);
      return history;
    }]);
    if (eligible.length) choices.set('messages', ['Manage messages', () => messageMaintenance(eligible)]);
    if (caps.includes('yak.agent_invites')) choices.set('invite', ['Invite an agent', () => inviteInstructions(channel)]);
    function draw(target, moveFocus, previous) {
      if (!valid(view, version)) return;
      composeTarget = target;
      showDestination(view, ['task', 'finding', 'invite'].includes(target));
      for (const select of selectors.querySelectorAll('select')) select.disabled = target === 'references';
      const change = destination.querySelector('.op-change');
      change.textContent = target === 'references' ? 'Details' : 'Change';
      returnReceipt();
      review.replaceChildren();
      content.replaceChildren();
      if (target) {
        const back = button('Back to actions', async () => {
          say('');
          if (knowledgeOnly) {
            composeTarget = null;
            await loadChannel(channel, thread?.id);
            if (panel && current?.board === view.board && current.channel === channel)
              (Array.from(content.querySelectorAll('[data-action]')).find(node => node.dataset.action === target) || destination.querySelector('summary'))?.focus();
          } else draw(null, true, target);
        });
        back.className = 'op-back';
        const choice = choices.get(target);
        const form = choice ? choice[1]() : h('p', {}, 'This action is unavailable at this destination.');
        content.append(back, form);
        if (moveFocus) (form.querySelector('input, textarea, select, summary, button') || back).focus();
        return;
      }
      if (task) {
        const actions = h('section', { 'aria-label': 'Task actions' }, h('h3', {}, `${task.title} · ${task.state}`));
        if (task.state === 'blocked' && task.direct_action_required === true) gateControls(task, actions);
        gateLabel(task, actions);
        review.append(actions);
      }
      const list = h('div', { class: 'op-action-list' });
      for (const [key, [label]] of choices) {
        const item = button(label, () => { say(''); draw(key, true); });
        item.dataset.action = key;
        list.append(item);
      }
      content.append(list.childElementCount ? list : h('p', {}, 'No actions available at this destination.'));
      if (moveFocus) (list.querySelector(`[data-action="${previous}"]`) || list.firstElementChild)?.focus();
    }
    draw(composeTarget, false);
  }
  async function changeDestination(load, resetAction = true) {
    if (!local) return load();
    if (resetAction) composeTarget = null;
    const opened = panel;
    await load();
    if (panel === opened && !panel.contains(document.activeElement)) destination.querySelector('summary')?.focus();
  }
  function showDestination(view, channelOnly = false) {
    const board = selectors.querySelector('[aria-label=Board]')?.selectedOptions[0]?.textContent;
    const path = [board, view?.channel && '#' + view.channel, !channelOnly && view?.thread?.title].filter(Boolean).join(' / ');
    const label = h('span', { class: 'op-path' }, path || 'Destination');
    const details = disclosure(label, selectors);
    details.className = 'op-destination';
    details.firstChild.append(h('span', { class: 'op-change' }, 'Change'));
    destination.replaceChildren(details);
  }
  function resetDestination() {
    returnReceipt();
    review.replaceChildren();
    if (local) showDestination();
    else destination.replaceChildren(selectors);
    selectors.querySelector('.op-channel').replaceChildren();
    selectors.querySelector('.op-thread').replaceChildren();
    const board = selectors.querySelector('[aria-label=Board]');
    if (board) board.disabled = false;
  }
  async function loadChannel(channel, threadId, notice = '', partialReceipt) {
    const priorFocus = partialReceipt && document.activeElement;
    say(notice);
    const version = ++sequence;
    dismissConfirmations(); resetDestination();
    const snapshot = current = Object.freeze({ ...current, channel, threadId, thread: null, task: null });
    refresh.disabled = false;
    const B = snapshot.B; content.replaceChildren('Reading current permissions and state…');
    const knowledgeMode = ['finding', 'references'].includes(composeTarget) && session.server.capabilities?.includes('yak.knowledge');
    try {
      const [perm, threads, actors] = await Promise.all([read('GET', `${B}/permissions`, { channel }), knowledgeMode ? [] : all(`${B}/threads`, 'threads', { channel, subtree: false }), knowledgeMode ? [] : all(`${B}/actors`, 'actors')]);
      if (!valid(snapshot, version) || !panel) return;
      let thread = null, task = null, messages = [];
      if (threadId) {
        const th = await read('GET', `${B}/threads/${enc(threadId)}`);
        if (!valid(snapshot, version) || !panel) return;
        thread = th.thread;
        if (!knowledgeMode) messages = await all(`${B}/threads/${enc(threadId)}/messages`, 'messages');
        if (!valid(snapshot, version) || !panel) return;
        if (th.thread.task_id) {
          task = await read('GET', `${B}/tasks/${enc(th.thread.task_id)}`);
          if (!valid(snapshot, version) || !panel) return;
        }
      }
      const view = current = Object.freeze({ ...snapshot, permissions: perm.capabilities, actors, thread, task });
      const select = h('select', { 'aria-label': 'Thread', onchange: () => valid(view, version) && changeDestination(() => loadChannel(channel, select.value)) }, h('option', { value: '' }, local ? 'Channel' : 'New thread / task'), threads.map((t) => h('option', { value: t.id, selected: t.id === threadId }, t.title)));
      selectors.querySelector('.op-thread').replaceChildren(field('Thread', select));
      content.replaceChildren();
      const sel = h('select', { 'aria-label': 'Channel', onchange: () => valid(view, version) && changeDestination(() => loadChannel(sel.value, '')) }, view.channels.map((c) => h('option', { value: c.path, selected: c.path === channel }, c.path)));
      panel.querySelector('.op-channel').replaceChildren(field('Channel', sel));
      if (knowledgeMode) {
        selectors.querySelector('.op-thread').replaceChildren();
        if (composeTarget === 'references') {
          selectors.querySelector('.op-board select').disabled = true;
          sel.disabled = true;
        }
        if (!local) { content.append(findingComposer(composeTarget === 'references')); return; }
      }
      if (local) {
        if (partialReceipt) composeTarget = null;
        localActions(view, version, messages, knowledgeMode);
      } else {
        const gate = task?.state === 'blocked' && task.direct_action_required === true;
        if (task) {
          const actions = h('section', { 'aria-label': 'Task actions' }, h('h3', {}, `${task.title} · ${task.state}`));
          if (gate) {
            const board = selectors.querySelector('[aria-label=Board]').selectedOptions[0]?.textContent || thread.board_id;
            review.append(h('p', {}, `Board: ${board} · Channel: ${channel} · Thread: ${thread.title}`), actions);
            gateControls(task, actions);
            destination.replaceChildren(disclosure('Change destination', selectors));
            const other = taskControls(task, h('div'));
            if (other.childElementCount) content.append(disclosure('Assignment and task settings', other));
          } else content.append(taskControls(task, actions));
          gateLabel(task, actions);
          const history = h('section', {}, 'Reading task history…');
          content.append(history);
          timeline(task, history, version);
        }
        const entries = messages.map(m => messageControls(m));
        if (gate) {
          if (entries.length) content.append(disclosure('Messages and maintenance', ...entries));
          const canCreate = rights('task_manage') && session.server.capabilities?.includes('yak.tasks');
          content.append(rights('post') ? disclosure(canCreate ? 'Reply or create a task' : 'Reply', composer()) : composer());
        } else content.append(...entries, composer());
      }
      if (partialReceipt && task && partialReceipt.querySelector('button')) {
        const heading = panel.querySelector('[aria-label="Task actions"] h3');
        heading.after(selectedReceipt);
        partialReceipt.replaceWith(receiptPosition);
        selectedReceipt.append(partialReceipt);
        partialReceipt.tabIndex = -1;
        if (document.activeElement === document.body) {
          // A retained draft may still be the operator's active editing target.
          if (draftEdits.has(priorFocus) && priorFocus.checkVisibility()) priorFocus.focus();
          else partialReceipt.focus();
        }
      }
    } catch (e) {
      if (version === sequence && session.active && !session.ending) {
        const reason = e.status === 404 ? 'Item gone or hidden.' : `Read failed: ${e.message}`;
        say([notice, reason].filter(Boolean).join(' '));
      }
    }
  }
  async function loadBoard(id, channel, thread) {
    say('');
    const version = ++sequence;
    dismissConfirmations();
    refresh.disabled = true;
    content.replaceChildren('Reading board…'); resetDestination();
    const snapshot = current = Object.freeze({ board: id, B: `/v1/boards/${enc(id)}`, generation: session.generation, actors: [], permissions: [] });
    try {
      const B = snapshot.B;
      const [channels, detail] = await Promise.all([all(`${B}/channels`, 'channels'), thread ? read('GET', `${B}/threads/${enc(thread)}`) : null]);
      if (!panel || !valid(snapshot, version)) return;
      channel = detail?.thread.channel_path || (channels.some((c) => c.path === channel) ? channel : channels[0]?.path);
      if (!channel) { say('No readable channel is available.'); return; }
      current = Object.freeze({ ...snapshot, channels });
      await loadChannel(channel, thread);
    } catch (e) { if (valid(snapshot, version)) say(e.status === 404 ? 'Item gone or hidden.' : e.message); }
  }
  async function open(context = route()) {
    if (!session.active || session.ending) return;
    const trigger = panel?.contains(document.activeElement) ? opener : document.activeElement;
    close(); opener = trigger; composeTarget = context.compose; local = !!document.body.dataset.local;
    status = h('p', { role: 'status', tabindex: '-1' }); content = h('div', {});
    refresh = button('Refresh permissions and state', () => current?.channel &&
      changeDestination(() => loadChannel(current.channel, current.threadId), false));
    refresh.disabled = true;
    review = h('div', { class: 'op-review' });
    const threadSelector = h('div', { class: 'op-thread' });
    selectors = h('div', {}, h('div', { class: 'op-board' }), h('div', { class: 'op-channel' }),
      local ? [threadSelector, refresh] : [refresh, threadSelector]);
    destination = h('div', {}, selectors);
    const panelName = local ? 'Board actions' : 'Operator tools';
    const heading = h('h2', {}, panelName), dismiss = button('Close', close);
    panel = h('dialog', { class: local ? 'op-workspace op-local' : 'op-workspace', 'aria-label': panelName },
      local ? h('header', {}, heading, dismiss) : [heading, dismiss], status, review, destination, content, receipts);
    if (local) showDestination();
    const openedPanel = panel, version = sequence;
    panel.addEventListener('keydown', (e) => e.stopPropagation());
    panel.addEventListener('cancel', (e) => { e.preventDefault(); close(); });
    if (local) {
      const backdrop = e => {
        if (e.target !== openedPanel) return false;
        const box = openedPanel.getBoundingClientRect();
        return e.clientX < box.left || e.clientX >= box.right || e.clientY < box.top || e.clientY >= box.bottom;
      };
      let pressedBackdrop = false;
      panel.addEventListener('pointerdown', e => { pressedBackdrop = e.isPrimary && e.button === 0 && backdrop(e); });
      panel.addEventListener('pointercancel', () => { pressedBackdrop = false; });
      panel.addEventListener('click', e => {
        if (pressedBackdrop && backdrop(e)) close();
        pressedBackdrop = false;
      });
    }
    document.body.append(panel);
    if (local) panel.showModal(); else panel.show();
    try {
      const boards = await all('/v1/boards', 'boards');
      if (panel !== openedPanel || sequence !== version) return;
      const selected = context.board || boards[0]?.id;
      const sel = h('select', { 'aria-label': 'Board', onchange: () => changeDestination(() => loadBoard(sel.value)) }, boards.map((b) => h('option', { value: b.id, selected: b.id === selected }, b.name)));
      panel.querySelector('.op-board').append(field('Board', sel));
      await loadBoard(selected, context.ch, context.t);
      if (panel === openedPanel && context.compose) {
        const input = context.compose === 'finding' ? 'input[aria-label="Finding title"]' :
          context.compose === 'references' ? 'textarea[aria-label="References"]' :
          context.compose === 'task' ? 'input[aria-label^="Task title "]' :
          context.compose === 'reply' ? 'textarea[aria-label^="Message "]' : 'input[aria-label^="Title "]';
        const target = panel.querySelector(input);
        if (target?.closest('details')) target.closest('details').open = true;
        target?.focus();
      }
    } catch (e) { if (panel === openedPanel && sequence === version) say(e.message); }
  }
  return { open, close, chatDraft, submittedChatDraft, update: () => { for (const b of document.querySelectorAll('[data-op-write]')) b.disabled = session.pending.size > 0 || session.ending; for (const node of document.querySelectorAll('.op-lease')) { const c = session.claims.get(node.dataset.taskPath); node.textContent = c ? `You hold this claim in this tab; ${Math.max(0, Math.ceil((c.deadline - session.mono()) / 1000))} seconds remaining. Renewing while this tab is open.` : 'Your claim ended. Refresh before acting again.'; } }, clear: () => { close(); drafts.clear(); receipts.replaceChildren(); document.querySelectorAll('.op-confirm').forEach((d) => d.remove()); } };
}
