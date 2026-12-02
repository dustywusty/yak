// Skin host: mounts one skin (#/board, #/forum; #/wall remains an alias) on one board.
// Board: ?b=<board id>, else the first readable board.

import { createStore, h } from './skin-kit.js';
import { createLiveChanges } from './live-changes.js';
import { wall } from './wall.js';
import { taskMap } from './task-map.js';
import { knowledge } from './knowledge.js';
import { forum } from './forum.js';

const SKINS = { board: wall, forum, knowledge, map: taskMap };

export function createSkins({ api, setStatus, onUnauthorized, hasKnowledge, hasLinks, changeReply, writableChannel }) {
  let cur = null;
  const root = () => document.getElementById('skin');

  // Keep negative visibility decisions across Forum mounts in this login session.
  const deniedByBoard = new Map();
  let lookup;
  async function mount(route) {
    lookup?.abort();
    let boardId = route.board;
    if (!boardId) {
      unmount();
      root().replaceChildren(h('p', { class: 'pad' }, 'Loading board…'));
      const request = lookup = new AbortController();
      const { boards } = await api('GET', '/v1/boards', {}, request.signal);
      if (request.signal.aborted) return;
      boardId = boards[0]?.id;
      if (!boardId) { unmount(); root().replaceChildren(h('p', { class: 'pad' }, 'No visible boards.')); return; }
    }
    if (['forum', 'knowledge'].includes(route.skin) && !route.board) {
      const query = new URLSearchParams(location.hash.split('?')[1]);
      query.set('b', boardId);
      history.replaceState(null, '', '#/' + route.skin + '?' + query);
    }
    for (const a of document.getElementById('nav').children) {
      const selected = a.dataset.view === `skin-${route.skin}`;
      a.classList.toggle('sel', selected);
      if (selected) a.setAttribute('aria-current', 'page');
      else a.removeAttribute('aria-current');
      if (a.dataset.view === 'term') a.href = `#/b/${encodeURIComponent(boardId)}`;
      if (a.dataset.view.startsWith('skin-')) a.href = `#/${a.dataset.view.slice(5)}?b=${encodeURIComponent(boardId)}`;
    }
    const key = `${route.skin}:${boardId}`;
    if (cur?.key === key) { cur.view.navigate?.(route, cur.store); return; }
    unmount();
    document.body.dataset.skin = route.skin;
    const el = root();
    el.className = `skin skin-${route.skin}`;
    el.replaceChildren(h('p', { class: 'pad' }, 'Loading board…'));
    if (route.skin === 'forum' && !deniedByBoard.has(boardId)) deniedByBoard.set(boardId, new Set());
    if (route.skin === 'knowledge' && !hasKnowledge()) {
      el.replaceChildren(h('section', { class: 'pad' }, h('h1', {}, 'Knowledge unavailable'),
        h('p', {}, 'This server does not offer the Knowledge view.'),
        h('a', { href: '#/b/' + encodeURIComponent(boardId) }, 'Open Chat')));
      return;
    }
    const view = SKINS[route.skin](el, { api, boardId, route, hasKnowledge, hasLinks, changeReply, writableChannel, deniedThreads: deniedByBoard.get(boardId), threadHref: (t) => `#/b/${encodeURIComponent(boardId)}?t=${encodeURIComponent(t)}` });
    const changes = createLiveChanges(el, document.getElementById('board-change'));
    const store = createStore({
      api, boardId, onUnauthorized,
      onStatus: (status) => {
        if (status === 'resyncing' || status === 'unavailable') changes.clear();
        setStatus(status);
        view.status?.(status, store);
      },
      onChange: () => view.render(store),
      onEvent: (ev) => {
        changes.record(ev, store);
        view.event?.(ev, store);
      },
    });
    const timer = view.tick && setInterval(() => store.S.board && view.tick(store), 1000);
    cur = { key, store, view, timer, changes };
  }

  function unmount() {
    lookup?.abort();
    lookup = null;
    if (!cur) {
      root().replaceChildren();
      delete document.body.dataset.skin;
      return;
    }
    cur.store.stop();
    clearInterval(cur.timer);
    cur.changes.dispose();
    cur.view.dispose?.();
    root().replaceChildren();
    delete document.body.dataset.skin;
    cur = null;
    setStatus(null);
  }

  return { mount, unmount, endSession() { unmount(); deniedByBoard.clear(); } };
}
