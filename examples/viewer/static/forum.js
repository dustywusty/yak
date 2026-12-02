// Board, channel and thread links use the same live board store.
import { elapsed, waitingReasons } from './agent-activity.js';
import { knowledgeHref } from './knowledge-route.js';
import { h } from './skin-kit.js';
import { requestLinks } from './request-links.js';
import { searchBox, searchWords, matchThread, replaceHashParams, rememberSearchFocus } from './search.js';

const unavailableThread = 'Thread unavailable.';
const date = (ts) => h('time', { datetime: ts }, new Date(ts).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' }));
const count = (n, noun) => n + ' ' + noun + (n === 1 ? '' : 's');

export function forum(root, { boardId, route, hasKnowledge, hasLinks, api, changeReply, writableChannel, deniedThreads }) {
  const sources = requestLinks({ api, boardId, changeReply });
  const targetsTask = () => new URLSearchParams(location.hash.split('?')[1]).get('section') === 'task';
  let taskTarget = targetsTask(), focusHeading = taskTarget || !!route.m;
  const related = (kind, target, label) => hasKnowledge() && h('a', {
    href: knowledgeHref(boardId, { target_kind: kind, target }),
  }, label);
  let request, loaded = false, error = '', ready = false;
  const href = (ch, t, task = false) => {
    const q = new URLSearchParams({ b: boardId });
    if (ch) q.set('ch', ch);
    if (t) q.set('t', t);
    if (task) q.set('section', 'task');
    if (!t && route.q) q.set('q', route.q);
    return '#/forum?' + q;
  };
  function reset() {
    sources.clear();
    request?.abort();
    request = null;
    loaded = false;
    error = '';
  }
  function load(st, id) {
    const controller = new AbortController();
    request = controller;
    st.loadMessages(id, controller.signal).then(() => {
      if (controller.signal.aborted) return;
      deniedThreads.delete(id);
      loaded = true;
    }).catch(e => {
      if (controller.signal.aborted) return;
      if (e.status === 403 || e.status === 404) deniedThreads.add(id);
      error = 'Could not load posts.';
    }).finally(() => {
      if (!controller.signal.aborted) render(st);
    });
  }
  function post(st, m, thread) {
    const actor = id => {
      const a = st.actor(id);
      return a ? '@' + a.handle + ' (' + a.kind + ')' : id;
    };
    const opening = m.id === thread.root_message_id || m.is_root;
    return h('article', { class: opening ? 'f-opening' : 'f-reply', 'data-live-message': m.id, id: 'forum-' + m.id, tabindex: '-1' },
      h('header', {}, h('strong', { class: 'f-author' }, actor(m.author_actor_id),
        m.on_behalf_of_actor_id ? ' for ' + actor(m.on_behalf_of_actor_id) : ''), date(m.created_at),
        h('a', { href: href(thread.channel_path, thread.id) + '&m=' + encodeURIComponent(m.id), title: 'Open post ' + m.seq }, 'No. ' + m.seq),
        !m.deleted && related('message', m.id, 'Findings citing this post')),
      h('p', {}, m.deleted ? 'Message deleted.' : m.text));
  }
  function taskDetails(st, thread) {
    if (!thread.task_id && !taskTarget) return null;
    const task = st.S.tasks.get(thread.task_id);
    const heading = h('h3', { id: 'forum-task-heading', tabindex: '-1' },
      task ? `Task ${st.num(task.id)} · ${task.title}` : 'Task details unavailable.');
    const panel = h('section', { class: 'f-summary', 'data-live-task': task?.id, 'aria-labelledby': heading.id }, heading);
    if (!task) return panel;
    const person = id => {
      const actor = st.actor(id);
      return actor ? '@' + actor.handle : id;
    };
    panel.append(h('div', { class: 'f-meta' }, h('strong', {}, task.state),
      task.assignee_actor_id && h('span', {}, 'Assigned to ' + person(task.assignee_actor_id)),
      st.gated(task) && h('span', {}, 'Approval pending')));
    if (task.state === 'blocked' || task.state === 'waiting') {
      for (const reason of waitingReasons(st, task)) {
        const dep = reason.task;
        if (dep && deniedThreads.has(dep.thread_id)) {
          panel.append(h('div', { class: 'f-meta' }, 'Prerequisite pending (details not visible)'));
          continue;
        }
        const target = dep && dep.id !== task.id && st.thread(dep.thread_id);
        panel.append(h('div', { class: 'f-meta' }, reason.text,
          target && h('a', { 'data-live-task': dep.id, href: href(target.channel_path, target.id, true) }, reason.number + ' ' + dep.title)));
      }
    }
    const claim = task.current_claim;
    if (task.state === 'claimed' && claim?.status === 'active' && st.S.lastSync) {
      const at = st.S.lastSync;
      panel.append(h('div', { class: 'f-meta' }, Date.parse(claim.expires_at) > at
        ? [`Claim held by ${person(claim.actor_id)} for ${elapsed(claim.acquired_at, at)} as of `, date(new Date(at).toISOString())]
        : 'Claim status unconfirmed'));
    }
    return panel;
  }
  function render(st) {
    if (!ready || !st.S.cursor) return;
    const restoreSearch = rememberSearchFocus(root);
    const focused = root.contains(document.activeElement) ? document.activeElement : null;
    const focusedCard = focused?.closest('.f-summary[data-thread]');
    const focusRegion = ['.f-head', '.f-directory', '.f-content'].find(selector => focused?.closest(selector));
    const directoryTop = root.querySelector('.f-directory ul')?.scrollTop || 0;
    const channels = st.S.channels;
    const thread = st.thread(route.t);
    const denied = deniedThreads.has(route.t);
    const ch = route.ch || (!denied && thread?.channel_path);
    const validChannel = !ch || channels.some(c => c.path === ch);
    const returnToIndex = () => h('a', { href: href(validChannel ? ch : null) },
      validChannel && ch ? `Return to #${ch} index` : 'Return to thread index');
    const inChannel = route.t ? [] : [...st.S.threads.values()].filter(t => !deniedThreads.has(t.id) && (!ch || t.channel_path === ch));
    const words = searchWords(route.q);
    const threads = inChannel.filter(t => matchThread(st, words, t))
      .sort((a,b) => b.updated_at.localeCompare(a.updated_at) || a.id.localeCompare(b.id));
    const directory = h('nav', { class: 'f-directory', 'aria-label': 'Channel directory' },
      h('h2', {}, 'Channels'), h('ul', {}, channels.map(c => h('li', { 'data-live-channel': c.path },
        h('a', { href: href(c.path), 'aria-current': ch === c.path ? 'location' : null }, '#' + c.path)))),
      channels.length ? null : h('p', {}, 'No readable channels.'));
    const taskLink = t => {
      const task = st.S.tasks.get(t.task_id);
      return task && h('a', { class: 'f-task', 'data-control': 'task', href: href(t.channel_path, t.id, true) }, 'Task ' + st.num(task.id) + ' · ' + task.state);
    };
    const section = h('section', { class: 'f-content' });
    const canReadRoute = validChannel && (thread ? !ch || thread.channel_path === ch : denied || route.m || taskTarget);
    if (route.t && canReadRoute && !request) load(st, route.t);
    const retry = () => h('button', { onclick: () => { reset(); render(st); } }, 'Retry');
    if (denied) {
      section.append(h('h2', {}, unavailableThread), h('p', { role: 'status' }, returnToIndex(),
        canReadRoute && error && [' · ', retry()]));
    } else if (canReadRoute && route.t && !thread && !loaded) {
      section.append(h('h2', {}, 'Opening thread'), h('p', { role: 'status' }, error ? [error, ' ', retry()] : 'Loading posts…'));
    } else if (!validChannel || (route.t && (!thread || thread.channel_path !== ch))) {
      section.append(h('h2', {}, route.t ? unavailableThread : 'Channel unavailable.'), h('p', {}, returnToIndex()));
    } else if (route.t) {
      section.append(h('h2', { 'data-live-thread': thread.id }, thread.title), h('div', { class: 'f-meta' },
        h('a', { href: href(ch) }, '#' + ch),
        related('thread', thread.id, 'Findings citing this thread'),
        st.S.tasks.has(thread.task_id) && related('task', thread.task_id, 'Findings citing this task'),
        hasKnowledge() && thread.labels?.kind === 'knowledge' && h('a', { href: knowledgeHref(boardId, { finding: thread.id }) }, 'Open finding'),
        document.body.dataset.operator && h('button', { type: 'button', onclick: () =>
          window.dispatchEvent(new CustomEvent('yak-operator-open', { detail: { board: boardId, ch, t: thread.id } })) }, 'Reply / task actions')));
      const details = taskDetails(st, thread);
      if (details) section.append(details);
      if (hasLinks?.() && loaded && !error) {
        section.append(sources.forThread(thread, !!writableChannel(st.S.channels, ch, true)));
      }
      if (error) section.append(h('p', { role: 'status' }, error, ' ', retry()));
      else if (!loaded) section.append(h('p', { role: 'status' }, 'Loading posts…'));
      else {
        const posts = st.messages(thread.id);
        for (const m of posts) section.append(post(st, m, thread));
        if (!posts.length) section.append(h('p', {}, 'No posts.'));
      }
    } else {
      section.append(h('h2', {}, ch ? '#' + ch : 'All threads', h('small', {},
        route.q ? `${threads.length} of ${count(inChannel.length, 'thread')}` : count(threads.length, 'thread'))));
      section.append(h('div', { class: 'f-search', role: 'search' }, searchBox({ label: 'Search threads', value: route.q,
        onInput: (q) => { route = { ...route, q: q.trim() ? q : '' }; replaceHashParams({ q: route.q }); render(st); } }),
        route.q && h('a', { href: '#/forum?' + new URLSearchParams({ b: boardId, ...(ch ? { ch } : {}) }), class: 'f-clear' }, 'Clear filters')));
      if (ch && hasKnowledge()) section.append(h('p', {}, related('channel', ch, 'Findings citing this channel')));
      for (const t of threads) {
        const opening = st.S.msgs.get(t.id)?.get(t.root_message_id);
        section.append(h('article', { class: 'f-summary', 'data-thread': t.id, 'data-live-thread': t.id, 'data-live-task': st.S.tasks.get(t.task_id)?.id },
          h('h3', {}, h('a', { 'data-control': 'title', href: href(t.channel_path, t.id) }, t.title)),
          h('div', { class: 'f-meta' }, h('a', { 'data-control': 'channel', href: href(t.channel_path) }, '#' + t.channel_path),
            h('span', {}, t.message_count === 2 ? '1 reply' : Math.max(0, t.message_count - 1) + ' replies'),
            date(t.updated_at), taskLink(t)),
          opening && !opening.deleted && h('p', {}, opening.text)));
      }
      if (!threads.length) section.append(h('p', {}, route.q ? 'No threads match these filters.' : 'No threads.'));
    }
    section.firstChild.tabIndex = -1;
    root.replaceChildren(h('div', { class: 'f-page' },
      h('header', { class: 'f-head' }, h('h1', {}, st.S.board.name, h('span', {}, ' / Forum')),
        h('nav', { 'aria-label': 'Forum navigation' }, h('a', { href: href() }, 'Thread index'),
          validChannel && ch && [' / ', h('a', { href: href(ch) }, '#' + ch)]),
        !document.body.dataset.local && h('small', {}, document.body.dataset.operator ? 'Read-only view · Operator tools available' : 'Read-only view')),
      h('div', { class: 'f-columns' }, directory, section)));
    directory.querySelector('ul').scrollTop = directoryTop;
    const taskHeading = section.querySelector('#forum-task-heading');
    if (focusHeading && (!route.m || loaded || error || denied)) {
      const post = route.m && document.getElementById('forum-' + route.m);
      (post || (taskTarget && taskHeading) || section.firstChild).focus();
      focusHeading = false;
    } else if (focused?.isConnected && focused.closest('.f-link')) {
      focused.focus({ preventScroll: true });
    } else if (focused?.matches('.f-opening[id],.f-reply[id]')) {
      (document.getElementById(focused.id) || section.firstChild).focus({ preventScroll: true });
    } else if (focused?.id === 'forum-task-heading') {
      (taskHeading || section.firstChild).focus({ preventScroll: true });
    } else if (focusedCard) {
      const card = section.querySelector(`.f-summary[data-thread="${CSS.escape(focusedCard.dataset.thread)}"]`);
      const control = card?.querySelector(`[data-control="${focused.dataset.control}"]`);
      (control || section.firstChild).focus({ preventScroll: true });
    } else if (focused?.matches('input[data-page-search]')) {
      restoreSearch();
    } else if (focusRegion) {
      const candidates = [...root.querySelector(focusRegion).querySelectorAll('a,button,h2')];
      const next = candidates.find(el => el.tagName === focused.tagName && el.textContent === focused.textContent && el.href === focused.href) ||
        candidates.find(el => focused.href ? el.href === focused.href : el.tagName === focused.tagName && focused.tagName === 'H2');
      next?.focus({ preventScroll: true });
    }
  }
  return {
    render,
    navigate(next, st) {
      const target = targetsTask();
      if (next.t === route.t && next.ch === route.ch && next.m === route.m && taskTarget === target) {
        if ((next.q || '') !== (route.q || '')) { route = next; render(st); }
        return;
      }
      taskTarget = target;
      reset(); route = next; focusHeading = true; root.scrollTop = 0; render(st);
    },
    status(state) {
      if (state === 'live') ready = true;
      if (state === 'resyncing' || state === 'unavailable' || (!ready && state === 'reconnecting')) {
        ready = false;
        reset();
        root.replaceChildren(h('p', { class: 'pad', role: 'status' }, state === 'unavailable' ? 'Board unavailable.' :
          state === 'reconnecting' ? 'Could not load board. Reconnecting…' : 'Loading board…'));
      }
    },
    dispose: reset,
  };
}
