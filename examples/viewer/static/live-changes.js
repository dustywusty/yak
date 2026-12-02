// A snapshot is a baseline. Only committed events delivered after it can cue a row.
const duration = 1450;
const statusOwner = new WeakMap();
const taskVerbs = new Map(Object.entries({
  created: 'created', claimed: 'claimed', completed: 'completed', failed: 'reported a failure on',
  released: 'released', blocked: 'blocked', unblocked: 'unblocked', canceled: 'canceled',
  assigned: 'changed the assignment on', reopened: 'reopened', updated: 'updated',
  dependencies_changed: 'updated dependencies for', brief_updated: 'updated the brief for',
  brief_redacted: 'redacted the brief for',
}));

function describe(ev, store) {
  const p = ev.payload || {};
  const task = p.task;
  const message = p.message;
  const threadId = ev.thread_id || task?.thread_id || message?.thread_id || p.thread?.id;
  const thread = p.thread || store?.thread?.(threadId);
  const channel = task?.channel_path || message?.channel_path || thread?.channel_path || p.channel?.path;
  const topic = task?.title || p.thread_title || thread?.title;
  const subject = topic ? '“' + topic + '”' : channel ? '#' + channel : 'the thread';
  const [kind, action] = ev.type.split('.');
  const actorId = ev.actor_id || message?.author_actor_id;
  const name = store?.actor?.(actorId)?.handle;
  const who = name ? '@' + name : 'Someone';
  let text, tone = 'accent';
  if (kind === 'task' && task) {
    const title = topic ? subject : 'the task';
    if (action === 'claim_expired') text = 'Claim expired on ' + title;
    else if (action === 'became_ready') text = title + ' is ready';
    else if (taskVerbs.has(action)) text = who + ' ' + taskVerbs.get(action) + ' ' + title;
    if (action === 'completed') tone = 'good';
    if (action === 'blocked' || action === 'claim_expired') tone = 'warn';
    if (action === 'failed') tone = 'danger';
  } else if (ev.type === 'thread.created') {
    text = who + (thread?.labels?.kind === 'knowledge' ? ' saved a finding ' : ' posted ') + subject;
  } else if (ev.type === 'thread.updated') {
    text = who + ' updated ' + subject;
  } else if (ev.type === 'message.created') {
    text = who + ' replied in ' + subject;
  } else if (ev.type === 'message.edited' || ev.type === 'message.deleted' || ev.type === 'message.labels_changed') {
    const verb = action === 'deleted' ? 'removed a post' : action === 'edited' ? 'edited a post' : 'updated labels';
    text = who + ' ' + verb + ' in ' + subject;
  } else if (ev.type === 'channel.created' && channel) {
    text = who + ' created #' + channel;
  }
  // Lease renewals, heartbeats and projection invalidations still update the
  // store. They must not announce a new piece of work or replay the last cue.
  if (!text) return;
  return { text, tone, unknownActor: !name && text.startsWith(who + ' ') && actorId, targets: {
    task: task?.id || p.task_id || thread?.task_id, thread: threadId, message: message?.id,
    channel, event: ev.id, board: ev.board_id || store?.S?.board?.id,
  } };
}

const attr = kind => 'data-live-' + kind;
const selector = ['task', 'thread', 'message', 'channel', 'event', 'board'].map(key => '[' + attr(key) + ']').join(',');
const keyOf = (kind, id) => kind + ':' + id;

export function createLiveChanges(root, status) {
  const recent = new Map(), painted = new Map();
  const actorRetry = new Map();
  const owner = Symbol();
  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  let latest, timer, queued = false, disposed = false;

  function unpaint(node, mark) {
    mark.animation?.cancel();
    if (node !== status || statusOwner.get(node) === owner) delete node.dataset.yakRecent;
    painted.delete(node);
  }

  function paint(node, cue, at) {
    const previous = painted.get(node);
    if (previous?.cue === cue) return;
    if (previous) unpaint(node, previous);
    node.dataset.yakRecent = cue.tone;
    // Begin a replacement DOM node at the original event's place in the fade.
    // Rerendering a list or ticking a clock must never restart the highlight.
    let animation;
    if (!reduced.matches && node.animate) {
      animation = node.animate([
        { backgroundColor: 'var(--yak-change-tint)', offset: 0 },
        { backgroundColor: 'var(--yak-change-tint)', offset: 0.25 },
        {},
      ], { duration, easing: 'ease-out' });
      animation.currentTime = Math.max(0, at - cue.start);
    }
    painted.set(node, {cue, animation});
  }

  function refresh() {
    queued = false;
    if (disposed || !latest) return;
    const at = performance.now();
    for (const [key, cue] of recent) if (at >= cue.start + duration) recent.delete(key);
    const visible = new Map();
    if (recent.size) {
      for (const node of root.querySelectorAll(selector)) {
        let newest;
        for (const kind of Object.keys(latest.targets)) {
          const value = node.getAttribute(attr(kind));
          const cue = value && recent.get(keyOf(kind, value));
          if (cue && (!newest || cue.start >= newest.start)) newest = cue;
        }
        if (newest) visible.set(node, newest);
      }
    }
    if (status && statusOwner.get(status) === owner && at < latest.start + duration) visible.set(status, latest);
    for (const [node, mark] of painted) if (!visible.has(node)) unpaint(node, mark);
    for (const [node, cue] of visible) paint(node, cue, at);
    clearTimeout(timer);
    if (recent.size) {
      let expires = Infinity;
      for (const cue of recent.values()) expires = Math.min(expires, cue.start + duration);
      timer = setTimeout(refresh, Math.max(1, Math.ceil(expires - at)));
    } else observer.disconnect();
  }

  function schedule() {
    if (!queued) { queued = true; queueMicrotask(refresh); }
  }
  const observer = new MutationObserver(schedule);
  function motionChanged() {
    for (const [node, mark] of painted) unpaint(node, mark);
    schedule();
  }
  reduced.addEventListener('change', motionChanged);

  function caption(cue) {
    if (!status || statusOwner.get(status) !== owner) return;
    const name = cue.store?.S?.board?.name;
    const line = root.hasAttribute('data-live-directory') && name ? name + ' · ' + cue.text : cue.text;
    if (status.textContent !== line) status.textContent = line;
  }

  function clear() {
    observer.disconnect();
    clearTimeout(timer);
    recent.clear();
    actorRetry.clear();
    latest = null;
    for (const [node, mark] of painted) unpaint(node, mark);
    if (status && statusOwner.get(status) === owner) {
      statusOwner.delete(status);
      status.textContent = '';
    }
  }

  return {
    record(ev, store) {
      if (disposed || !ev?.type) return;
      const board = store?.S?.board;
      if (board?.id && ev.board_id && ev.board_id !== board.id) return;
      const cue = describe(ev, store);
      if (!cue) return;
      if (root.hasAttribute('data-live-directory')) {
        // Several boards can have #general, and resource IDs are board scoped.
        cue.targets = {board: cue.targets.board, event: ev.id};
      }
      cue.start = performance.now();
      cue.event = ev;
      cue.store = store;
      latest = cue;
      for (const [kind, value] of Object.entries(cue.targets)) if (value) recent.set(keyOf(kind, value), cue);
      if (status) { statusOwner.set(status, owner); caption(cue); }
      if (cue.unknownActor && store?.refreshActors) {
        const key = JSON.stringify([cue.targets.board, cue.unknownActor]);
        if (!(actorRetry.get(key) > cue.start)) {
          if (actorRetry.size >= 128) actorRetry.delete(actorRetry.keys().next().value);
          actorRetry.set(key, cue.start + 30000);
          store.refreshActors().then(() => {
            // A newer event may have arrived during the lookup. Correct only
            // the still-visible caption, without replaying its highlight.
            if (latest?.unknownActor !== cue.unknownActor || latest.targets.board !== cue.targets.board) return;
            latest.text = describe(latest.event, latest.store).text;
            caption(latest);
          });
        }
      }
      observer.observe(root, {childList: true, subtree: true});
      schedule();
    },
    clear,
    dispose() { disposed = true; clear(); reduced.removeEventListener('change', motionChanged); },
  };
}
