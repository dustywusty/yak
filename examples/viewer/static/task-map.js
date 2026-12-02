// Actor, task and prerequisite relationships from the authorized board projection.
import { h, now } from './skin-kit.js';
import { activityClock } from './agent-activity.js';
import { searchBox, searchWords, matchTask, replaceHashParams, rememberSearchFocus } from './search.js';

const STATES = ['ready', 'claimed', 'waiting', 'blocked', 'completed', 'failed', 'canceled'];

export function taskMap(root, { boardId, route, threadHref, writableChannel }) {
  let showSettled = false, status = 'connecting', nextExpiry = Infinity, store = null;
  const read = (r) => ({ q: r.q || '', state: STATES.includes(r.state) ? r.state : '', agent: r.agent || '', ch: r.ch || '' });
  let f = read(route);
  const filtered = () => !!(f.q || f.state || f.agent || f.ch);
  function setFilters(changes) {
    Object.assign(f, changes);
    replaceHashParams(changes);
    if (store) render(store);
  }
  const title = h('h1', {}, 'Task map');
  const head = h('header', { class: 'map-header' }, title);
  const freshness = h('p', { class: 'map-freshness', role: 'status' });
  const groups = h('div', { class: 'map-groups' });
  const toggle = h('input', { type: 'checkbox' });
  const settledFilter = h('label', { class: 'map-filter' }, toggle, h('span'));
  const count = h('span', { class: 'map-count' });
  const search = searchBox({ label: 'Search tasks', value: f.q, onInput: (q) => setFilters({ q: q.trim() ? q : '' }) });
  const select = (key, first) => h('select', { 'aria-label': first, onchange: (e) => setFilters({ [key]: e.target.value }) });
  const stateSel = select('state', 'All states'), agentSel = select('agent', 'All people and agents'), chSel = select('ch', 'All channels');
  const clear = h('button', { type: 'button', onclick: () => { search.value = ''; setFilters({ q: '', state: '', agent: '', ch: '' }); search.focus(); } }, 'Clear filters');
  let optionKey = '';
  function fillOptions(st) {
    const actorIds = new Set();
    for (const t of st.tasks()) for (const id of [t.owner_actor_id, t.assignee_actor_id, t.current_claim?.actor_id]) if (id) actorIds.add(id);
    const key = JSON.stringify([[...actorIds].map(id => st.handle(id)), st.S.channels.map(c => c.path)]);
    if (key !== optionKey) {
      optionKey = key;
      const fill = (el, first, options) => el.replaceChildren(h('option', { value: '' }, first), ...options.map(([v, l]) => h('option', { value: v }, l)));
      fill(stateSel, 'All states', STATES.map(s => [s, s]));
      fill(agentSel, 'All people and agents', [...actorIds].map(id => [id, '@' + st.handle(id)]).sort((a, b) => a[1].localeCompare(b[1])));
      fill(chSel, 'All channels', st.S.channels.map(c => [c.path, '#' + c.path]));
    }
    stateSel.value = f.state; agentSel.value = f.agent; chSel.value = f.ch;
    if (search.value !== f.q && document.activeElement !== search) search.value = f.q;
  }
  function keep(st, t) {
    if (f.state && t.state !== f.state) return false;
    if (f.agent && ![t.owner_actor_id, t.assignee_actor_id, t.current_claim?.actor_id].includes(f.agent)) return false;
    if (f.ch && !(t.channel_path === f.ch || t.channel_path.startsWith(f.ch + '/'))) return false;
    return matchTask(st, searchWords(f.q), t);
  }
  root.replaceChildren(h('div', { class: 'map-page' }, head, freshness,
    h('div', { class: 'map-controls', role: 'search', 'aria-label': 'Filter tasks' }, search, stateSel, agentSel, chSel),
    h('div', { class: 'map-bar' }, count, clear, settledFilter), groups));

  function taskRow(st, task, claimed) {
    const dependencies = [];
    for (const dep of task.dependencies || []) {
      const visible = st.S.tasks.get(dep.task_id);
      const state = visible?.state || dep.state;
      if (state === 'completed') continue;
      dependencies.push(h('li', { 'data-live-task': visible?.id }, 'Needs ',
        visible ? h('a', { href: threadHref(visible.thread_id) }, visible.title)
          : h('span', {}, 'Prerequisite'),
        h('span', { class: 'map-state' }, state)));
    }
    if (task.unreadable_dependencies_pending) dependencies.push(h('li', {}, 'Prerequisite pending (details not visible)'));
    const relation = claimed
      ? h('time', { datetime: task.current_claim.expires_at, title: task.current_claim.expires_at },
        'Claim until ' + new Date(task.current_claim.expires_at).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' }))
      : task.assignee_actor_id ? 'Assigned' : 'Unassigned';
    return h('li', { class: 'map-task', 'data-id': task.id }, h('div', { class: 'map-task-node', 'data-live-task': task.id, 'data-live-thread': task.thread_id },
      h('div', { class: 'map-task-meta' }, st.num(task.id), ' · #', task.channel_path),
      h('a', { href: threadHref(task.thread_id) }, task.title),
      h('div', { class: 'map-task-info' }, h('strong', { 'data-state': task.state }, task.state),
        ' · ', task.state === 'claimed' && !claimed ? 'Claim unconfirmed' : relation),
      task.block?.reason ? h('div', { class: 'map-reason' }, task.block.reason) : null),
      dependencies.length ? h('ul', { class: 'map-deps', 'aria-label': 'Unfinished prerequisites' }, dependencies) : null);
  }

  function render(st) {
    store = st;
    if (!st.S.board) return;
    const restoreSearch = rememberSearchFocus(root);
    fillOptions(st);
    const activeLink = groups.contains(document.activeElement) && document.activeElement.closest('a');
    const oldFocus = activeLink && [activeLink.closest('.map-task').dataset.id, activeLink.getAttribute('href')];
    const all = st.tasks();
    const settledCount = all.filter(st.settled).length;
    // Choosing a finished state shows those tasks without the toggle.
    const matching = all.filter(t => keep(st, t));
    const shown = matching.filter(t => showSettled || !st.settled(t) || (f.state && st.settled(t)));
    const byActor = new Map();
    nextExpiry = Infinity;
    const at = now();
    for (const t of shown) {
      const claim = t.state === 'claimed' && t.current_claim?.status === 'active' && t.current_claim;
      const expires = Date.parse(claim?.expires_at);
      const claimed = expires > at;
      if (claimed) nextExpiry = Math.min(nextExpiry, expires);
      const id = (claimed ? claim.actor_id : t.assignee_actor_id) || '';
      if (!byActor.has(id)) byActor.set(id, []);
      byActor.get(id).push(taskRow(st, t, claimed));
    }
    title.textContent = st.S.board.name + ' · Task map';
    toggle.onchange = () => { showSettled = toggle.checked; render(st); };
    const settledMatching = matching.filter(st.settled).length;
    settledFilter.hidden = !settledMatching || !!f.state;
    settledFilter.lastChild.textContent = `Include finished tasks (${settledMatching})`;
    clear.hidden = !filtered();
    count.textContent = shown.length === all.length ? `${all.length} task${all.length === 1 ? '' : 's'}` :
      `${shown.length} of ${all.length} tasks`;
    const trees = [...byActor].map(([id, rows]) => {
      const actor = st.actor(id);
      const name = id ? '@' + st.handle(id) : 'Unassigned';
      return h('section', { class: 'map-tree' }, h('h2', {}, h('span', {}, name),
        h('small', {}, [actor?.kind, rows.length + (rows.length === 1 ? ' task' : ' tasks')].filter(Boolean).join(' · '))),
        h('ul', { class: 'map-branches', 'aria-label': name + ' tasks' }, rows));
    });
    if (!trees.length && filtered()) {
      trees.push(h('section', { class: 'map-empty' }, h('h2', {}, 'No tasks match these filters.'),
        h('p', {}, settledMatching && !showSettled ? 'Include finished tasks or change the filters.' : 'Change the words or filters to see more tasks.')));
    } else if (!trees.length) {
      const channel = writableChannel(st.S.channels, '', true);
      const title = !st.S.cursor ? 'Loading tasks…' : settledCount ? 'All tasks are finished' : 'No tasks yet';
      trees.push(h('section', { class: 'map-empty' }, h('h2', {}, title),
        st.S.cursor ? h('p', {}, settledCount ? 'Include finished tasks to see their relationships.'
          : 'Tasks appear here as they are created. A claim or assignment connects a task to its actor.') : null,
        st.S.cursor && channel ? h('button', { type: 'button', class: 'w-create',
          onclick: () => window.dispatchEvent(new CustomEvent('yak-operator-open', { detail: { board: boardId, ch: channel.path, compose: 'task' } })) }, 'Create a task') : null));
    }
    groups.replaceChildren(...trees);
    if (oldFocus) {
      const row = groups.querySelector(`[data-id="${CSS.escape(oldFocus[0])}"]`);
      const link = [...(row?.querySelectorAll('a') || [])].find(a => a.getAttribute('href') === oldFocus[1]);
      // A prerequisite can finish, or the task itself can leave the filtered map.
      const next = link || row?.querySelector('a') || (settledFilter.hidden ? null : toggle);
      next?.focus({ preventScroll: true });
    }
    restoreSearch();
    tick(st);
  }

  function navigate(next, st) {
    f = read(next);
    search.value = f.q;
    render(st);
  }

  function tick(st) {
    if (now() >= nextExpiry) { render(st); return; }
    const { stale } = activityClock(st, status);
    const message = stale ? 'Last known board data. Claims and waits may have changed.' : '';
    freshness.hidden = !stale;
    if (freshness.textContent !== message) freshness.textContent = message;
  }
  return { render, navigate, tick, status(value, st) { status = value; if (st.S.board) tick(st); } };
}
