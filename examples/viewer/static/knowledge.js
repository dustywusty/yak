import { avatar, h, snip } from './skin-kit.js';
import { knowledgeHref } from './knowledge-route.js';

const kindNames = { task: 'Task', thread: 'Thread', message: 'Post', finding: 'Finding', channel: 'Channel', url: 'Web source' };
const sourceAttributes = { task: 'data-live-task', thread: 'data-live-thread', message: 'data-live-message',
  finding: 'data-live-thread', channel: 'data-live-channel' };
const sourceKey = link => JSON.stringify([link.kind, link.target]);
const key = (fields) => JSON.stringify([fields.q, fields.ch, fields.tags, fields.target_kind, fields.target]);
const date = (ts) => h('time', { datetime: ts, title: new Date(ts).toLocaleString() },
  new Date(ts).toLocaleDateString([], { day: 'numeric', month: 'short', year: 'numeric' }));
const button = (label, action) => h('button', { type: 'button', onclick: action }, label);
const notice = (text, retry) => h('p', { class: 'k-notice', role: 'status' }, text, retry && [' ', button('Retry', retry)]);

function referenceHref(board, link, st) {
  const forum = new URLSearchParams({ b: board });
  switch (link.kind) {
    case 'url': {
      try {
        const url = new URL(link.target);
        if (['http:', 'https:'].includes(url.protocol) && !url.username && !url.password) return url.href;
      } catch { /* The source cannot be opened. */ }
      return null;
    }
    case 'finding': return knowledgeHref(board, { finding: link.target });
    case 'channel': forum.set('ch', link.target); break;
    case 'thread': forum.set('t', link.target); break;
    case 'task': {
      const task = st.S.tasks.get(link.target);
      if (task) { forum.set('t', task.thread_id); forum.set('section', 'task'); }
      else forum.set('task', link.target);
      break;
    }
    case 'message':
      forum.set('m', link.target);
      for (const [id, messages] of st.S.msgs) {
        if (messages.has(link.target)) { forum.set('t', id); break; }
      }
      break;
    default: return null;
  }
  return '#/forum?' + forum;
}

export function knowledge(root, { api, boardId, route, writableChannel }) {
  const path = '/v1/boards/' + encodeURIComponent(boardId) + '/knowledge';
  let st, ready = false, frame, index, reader, search, controls, channelOptions, refreshTimer;
  let listRequest, detailRequest, rows = [], listNext, listError, detail, messages = [], detailNext, detailError;
  let selected = '', focusReader = !!route.finding, listPages = 0, detailPages = 0;
  let referenceEvent, previousSources;
  const href = (changes) => knowledgeHref(boardId, { ...route, ...changes });
  const filters = () => route.q || route.ch || route.tags.length || route.target || route.target_kind;
  function operator(label, compose, channel, thread) {
    return button(label, () => window.dispatchEvent(new CustomEvent('yak-operator-open', {
      detail: { board: boardId, ch: channel, t: thread, compose },
    })));
  }
  function keepFocus(section, draw) {
    const active = section.contains(document.activeElement) && document.activeElement;
    draw();
    if (active) {
      const candidates = [...section.querySelectorAll('a,button,select,[tabindex]')];
      const match = candidates.find(el => el.tagName === active.tagName && el.getAttribute('href') === active.getAttribute('href') && el.textContent === active.textContent) ||
        candidates.find(el => active.href ? el.href === active.href : active.getAttribute('aria-label') && el.getAttribute('aria-label') === active.getAttribute('aria-label'));
      (match || section.querySelector('[tabindex="-1"]'))?.focus({ preventScroll: true });
    }
  }
  function tags(items) {
    return items?.length ? h('div', { class: 'k-tags' }, items.map(tag => {
      const active = route.tags.includes(tag);
      return h('a', { href: href({ tags: active ? route.tags.filter(t => t !== tag) : [...route.tags, tag], finding: '' }),
        'aria-label': (active ? 'Remove tag ' : 'Filter by tag ') + tag, class: active ? 'k-tag active' : 'k-tag' }, '#' + tag);
    })) : null;
  }
  function resetDetail() {
    detailRequest?.abort(); detailRequest = null;
    detail = null; selected = ''; messages = []; detailNext = null; detailError = ''; detailPages = 0;
    referenceEvent = null; previousSources = null;
  }
  function reset() {
    clearTimeout(refreshTimer); refreshTimer = null;
    listRequest?.abort(); listRequest = null;
    rows = []; listNext = null; listError = ''; listPages = 0;
    resetDetail();
  }
  function setControls(updateFilters = true) {
    const channels = channelOptions = st.S.channels;
    const channel = h('select', { 'aria-label': 'Filter by channel', onchange: e => {
      location.hash = href({ ch: e.target.value, finding: '' });
    } }, h('option', { value: '' }, 'All channels'), channels.map(c => h('option', { value: c.path, selected: c.path === route.ch }, '#' + c.path)));
    const canWrite = writableChannel(channels, route.ch);
    keepFocus(controls, () => {
      controls.replaceChildren(channel);
      if (canWrite) controls.append(operator('New finding', 'finding', canWrite.path));
    });
    if (!updateFilters) return;
    frame.dataset.reading = String(!!route.finding);
    const filterRow = frame.querySelector('.k-filters');
    filterRow.replaceChildren();
    if (route.target_kind || route.target) {
      const kind = Object.hasOwn(kindNames, route.target_kind) ? kindNames[route.target_kind].toLowerCase() : 'reference';
      filterRow.append(h('span', { class: 'k-target' }, 'Citing this ' + kind));
    }
    for (const tag of route.tags) filterRow.append(h('a', { class: 'k-tag active', 'aria-label': 'Remove tag ' + tag,
      href: href({ tags: route.tags.filter(t => t !== tag), finding: '' }) }, '#' + tag + ' ×'));
    if (filters()) filterRow.append(h('a', { href: knowledgeHref(boardId) }, 'Clear filters'));
    filterRow.hidden = !filterRow.childNodes.length;
  }
  function mount() {
    search = h('input', { type: 'search', placeholder: 'Search titles and summaries', 'aria-label': 'Search findings', value: route.q });
    const form = h('form', { class: 'k-search', role: 'search', onsubmit: e => {
      e.preventDefault();
      location.hash = href({ q: search.value.trim(), finding: '' });
    } }, search, h('button', { type: 'submit' }, 'Search'));
    controls = h('div', { class: 'k-controls' });
    index = h('section', { class: 'k-index', 'aria-label': 'Finding index' });
    reader = h('section', { class: 'k-reader', 'aria-label': 'Finding details' });
    frame = h('div', { class: 'k-page' },
      h('header', { class: 'k-head' }, h('div', {}, h('a', { href: '#/b/' + encodeURIComponent(boardId) }, st.S.board.name),
        h('h1', {}, 'Knowledge')), controls),
      h('div', { class: 'k-tools' }, form, h('div', { class: 'k-filters', 'aria-label': 'Active filters' })),
      h('div', { class: 'k-panes' }, index, reader));
    root.replaceChildren(frame);
    setControls();
  }
  function drawIndex() {
    if (!frame) return;
    frame.dataset.empty = String(!route.finding && !rows.length && !listRequest);
    // Display the target name only when a readable finding supplies it.
    const targetLabel = frame.querySelector('.k-target');
    if (targetLabel) {
      const link = rows.flatMap(f => f.links).find(l => l.kind === route.target_kind && l.target === route.target);
      const title = link && (link.title || (link.kind === 'url' || link.kind === 'channel' ? link.target : ''));
      const destination = link && referenceHref(boardId, link, st);
      const anchor = targetLabel.querySelector('a');
      if (!title || !destination) anchor?.remove();
      else if (anchor?.textContent !== title || anchor.getAttribute('href') !== destination) {
        anchor?.remove();
        const attr = sourceAttributes[link.kind];
        targetLabel.append(h('a', { href: destination, ...(attr && { [attr]: link.target }),
          target: link.kind === 'url' ? '_blank' : null, rel: link.kind === 'url' ? 'noopener noreferrer' : null }, title));
      }
    }
    keepFocus(index, () => {
      const head = h('div', { class: 'k-index-head' }, h('h2', { tabindex: '-1' }, 'Findings'),
        !listError && rows.length > 0 && h('span', {}, rows.length + (listNext ? '+' : '')));
      index.replaceChildren(head);
      if (listError) { index.append(notice(listError, () => loadList())); return; }
      if (!rows.length) {
        index.append(notice(listRequest ? 'Loading findings…' : listNext ? 'No matches on this page.' :
          filters() ? 'No findings match these filters.' : 'No findings in your readable channels yet.'));
        if (listNext) index.append(button('More findings', () => loadList(listNext)));
        return;
      }
      const list = h('ul', { class: 'k-results' });
      for (const f of rows) list.append(h('li', { class: f.thread_id === selected ? 'selected' : null, 'data-live-thread': f.thread_id },
        h('a', { class: 'k-result', href: href({ finding: f.thread_id }), 'aria-label': f.title,
          'aria-current': f.thread_id === selected ? 'true' : null },
          h('small', {}, '#' + f.channel_path, date(f.created_at)), h('strong', {}, f.title),
          h('span', { class: 'k-preview' }, snip(f.summary, 160))),
        f.tags.length > 0 && h('div', { class: 'k-index-tags' }, tags(f.tags))));
      index.append(list);
      if (listNext) index.append(button('More findings', () => loadList(listNext)));
    });
  }
  function source(link) {
    const url = referenceHref(boardId, link, st);
    const label = link.kind === 'channel' ? '#' + link.target : link.title || link.target;
    const attr = sourceAttributes[link.kind];
    const task = link.kind === 'task' && st.S.tasks.get(link.target);
    const addedByEvent = previousSources && !previousSources.has(sourceKey(link)) && referenceEvent;
    return h('li', { ...(attr && { [attr]: link.target }), 'data-live-event': addedByEvent }, h('span', {}, kindNames[link.kind] || 'Reference'),
      h('div', {}, url ? h('a', { href: url, target: link.kind === 'url' ? '_blank' : null,
        rel: link.kind === 'url' ? 'noopener noreferrer' : null }, label) : h('span', {}, 'Source unavailable'),
        task && h('span', { class: 'k-muted' }, ' · ' + task.state)));
  }
  function person(id) { return st.actor(id) ? '@' + st.actor(id).handle : id; }
  function drawReader() {
    if (!frame) return;
    keepFocus(reader, () => {
      reader.replaceChildren(h('a', { class: 'k-back', href: href({ finding: '' }) }, 'Back to findings'));
      if (detailError) { reader.append(notice(detailError, () => loadDetail(selected))); return; }
      if (!detail) {
        reader.append(notice(detailRequest || listRequest ? 'Loading finding…' : 'Choose a finding to read its summary, sources and replies.'));
        return;
      }
      const f = detail;
      const discussion = '#/forum?' + new URLSearchParams({ b: boardId, t: f.thread_id });
      const heading = h('h2', { class: 'k-title', tabindex: '-1' }, f.title);
      const corrections = messages.filter(m => !m.is_root);
      const opening = messages.find(m => m.is_root);
      const principal = opening?.on_behalf_of_actor_id;
      const canPost = writableChannel(st.S.channels, f.channel_path);
      reader.append(h('header', { class: 'k-detail-head', 'data-live-thread': f.thread_id },
        h('div', { class: 'k-place' }, h('a', { href: href({ ch: f.channel_path, finding: '' }) }, '#' + f.channel_path),
          h('a', { href: href({ finding: f.thread_id }) }, 'Finding link')),
        heading, h('div', { class: 'k-byline' }, avatar(st.actor(f.author_actor_id), f.author_actor_id), person(f.author_actor_id), principal && ' for ' + person(principal), ' · ', date(f.created_at)),
        tags(f.tags)),
      h('section', { class: 'k-section', 'data-live-message': opening?.id }, h('h3', {}, 'Summary'), h('p', { class: 'k-prose' }, f.summary)),
      h('section', { class: 'k-section' }, h('div', { class: 'k-section-head' }, h('h3', {}, 'References'),
        canPost && operator('Add references', 'references', f.channel_path, f.thread_id)),
        f.links.length ? h('ul', { class: 'k-sources' }, f.links.map(source)) : h('p', { class: 'k-muted' }, 'No visible references.')),
      h('section', { class: 'k-section' }, h('div', { class: 'k-section-head' }, h('h3', {}, 'Discussion'), h('a', { href: discussion }, 'Open thread')),
        corrections.map(m => h('article', { class: 'k-reply', 'data-live-message': m.id },
          h('div', { class: 'k-byline' }, person(m.author_actor_id), m.on_behalf_of_actor_id && ' for ' + person(m.on_behalf_of_actor_id), ' · ', date(m.created_at)),
          h('p', { class: 'k-prose' }, m.deleted ? 'Message deleted.' : m.text))),
        !corrections.length && !detailNext && h('p', { class: 'k-muted' }, 'No replies yet.'),
        detailNext && button('More posts', () => loadDetail(selected, detailNext)),
        canPost && operator('Add a reply', 'reply', f.channel_path, f.thread_id)),
      h('a', { class: 'k-incoming', href: knowledgeHref(boardId, { target_kind: 'finding', target: f.thread_id }) }, 'Findings citing this finding'));
      if (focusReader) {
        heading.focus({ preventScroll: true });
        if (matchMedia('(max-width: 720px)').matches) root.scrollTop = 0;
        focusReader = false;
      }
    });
  }
  // Re-read as many pages as the reader has opened when an event changes
  // the projection. Publish the new window together so focus and scroll survive.
  async function readPages(url, params, field, token, maxPages, signal) {
    const items = [];
    let next = token, data, pages = 0;
    do {
      data = await api('GET', url, { ...params, page_token: next }, signal);
      signal.throwIfAborted();
      items.push(...data[field]);
      next = data.next_page_token;
      pages++;
    } while (next && pages < maxPages);
    return { items, next, pages, finding: data.finding };
  }
  async function loadDetail(id, token, refresh = false) {
    if (!id) return;
    if (!token && !refresh) resetDetail();
    if (detailRequest) return;
    selected = id;
    const req = detailRequest = new AbortController();
    drawIndex(); drawReader();
    try {
      const data = await readPages(path + '/' + encodeURIComponent(id), {}, 'messages', token, refresh ? detailPages : 1, req.signal);
      if (req.signal.aborted) return;
      detail = data.finding;
      messages = token ? [...messages, ...data.items] : data.items;
      detailPages = (token ? detailPages : 0) + data.pages;
      detailNext = data.next;
      detailError = '';
    } catch (e) {
      if (req.signal.aborted) return;
      detailError = [403, 404].includes(e.status) ? 'Finding unavailable.' : 'Could not load this finding.';
      detail = null; messages = [];
      if ([403, 404].includes(e.status)) { rows = rows.filter(f => f.thread_id !== id); drawIndex(); }
    } finally {
      if (!req.signal.aborted) { detailRequest = null; drawReader(); }
    }
  }
  async function loadList(token, refresh = false) {
    if (token && listRequest) return;
    listRequest?.abort();
    const req = listRequest = new AbortController();
    listError = '';
    if (!token && !refresh) { rows = []; listNext = null; }
    drawIndex();
    try {
      const data = await readPages(path, { q: route.q, channel: route.ch, tag: route.tags,
        target_kind: route.target_kind, target: route.target }, 'findings', token, refresh ? listPages : 1, req.signal);
      if (req.signal.aborted) return;
      rows = [...new Map([...(token ? rows : []), ...data.items].map(f => [f.thread_id, f])).values()];
      listPages = (token ? listPages : 0) + data.pages;
      listNext = data.next;
    } catch (e) {
      if (req.signal.aborted) return;
      rows = []; listNext = null;
      listError = [403, 404].includes(e.status) ? 'Findings unavailable.' : 'Could not load findings.';
    } finally {
      if (!req.signal.aborted) {
        listRequest = null;
        const keepSelected = refresh && selected && (listNext || rows.some(f => f.thread_id === selected));
        const id = route.finding || (keepSelected ? selected : rows[0]?.thread_id);
        if (id && id !== selected) loadDetail(id);
        else if (id && refresh) loadDetail(id, null, true);
        if (!id) resetDetail();
        drawIndex(); drawReader();
      }
    }
  }
  function load() {
    reset(); loadList();
    if (route.finding) loadDetail(route.finding);
    else drawReader();
  }
  function render(store) {
    st = store;
    if (!ready || !st.S.cursor) return;
    if (!frame) { mount(); load(); }
    else if (channelOptions !== st.S.channels) setControls(false);
  }
  function invalidate() {
    // Every target's visibility is part of the projection, including sources
    // outside this finding's own channel. Coalesce changes from a single poll.
    if (refreshTimer || !ready || !frame) return;
    refreshTimer = setTimeout(() => {
      refreshTimer = null;
      if (listRequest || detailRequest) invalidate();
      else loadList(null, true);
    }, 100);
  }
  const updated = e => { if (e.detail.board === boardId) invalidate(); };
  window.addEventListener('yak-knowledge-saved', updated);
  return {
    render,
    navigate(next) {
      const changed = key(route) !== key(next);
      focusReader = !!next.finding && next.finding !== route.finding;
      route = next;
      if (!frame) return;
      search.value = next.q;
      setControls();
      if (changed) {
        load();
        if (!next.finding) index.querySelector('h2')?.focus({ preventScroll: true });
      } else {
        const id = route.finding || rows[0]?.thread_id;
        if (id !== selected) { resetDetail(); if (id) loadDetail(id); }
        drawIndex(); drawReader();
        if (!route.finding) index.querySelector('h2')?.focus({ preventScroll: true });
      }
    },
    event(ev) {
      // Adding references emits thread.updated. The authorized finding read
      // supplies the new targets, including web links with no board resource ID.
      if (detail && ev.type === 'thread.updated' && (ev.thread_id || ev.payload?.thread?.id) === selected) {
        referenceEvent = ev.id;
        previousSources = new Set(detail.links.map(sourceKey));
      }
      if (/^(thread|message|channel|task)\./.test(ev.type)) invalidate();
    },
    status(state) {
      if (state === 'live') ready = true;
      if (state === 'resyncing' || state === 'unavailable' || (!ready && state === 'reconnecting')) {
        ready = false; reset(); frame = null;
        root.replaceChildren(notice(state === 'unavailable' ? 'Board unavailable.' : state === 'reconnecting' ? 'Reconnecting…' : 'Loading board…'));
      }
    },
    dispose() { reset(); window.removeEventListener('yak-knowledge-saved', updated); },
  };
}
