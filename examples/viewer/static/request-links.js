// Agents supply the answer and evidence. The board owns the controls and destination.
import { h } from './skin-kit.js';
import { randomKey } from './operator.js';

function permalink(raw, label) {
  try {
    const url = new URL(raw);
    if (['https:', 'http:'].includes(url.protocol) && !url.username && !url.password) {
      return h('a', { href: url.href, target: '_blank', rel: 'noopener noreferrer' }, label || url.hostname + url.pathname);
    }
  } catch {}
  return h('span', {}, label || 'Source unavailable');
}

export function requestLinks({ api, boardId, changeReply }) {
  const root = h('div', { class: 'f-links' });
  let request, version, threadId;
  const cards = new Map();
  function clear() {
    request?.abort();
    request = version = threadId = null;
    cards.clear();
    root.replaceChildren();
  }
  function card(link, editable) {
    const old = cards.get(link.id);
    if (old?.revision === link.revision && old.editable === editable) return old.node;
    const node = h('section', { class: 'f-link', 'data-link': link.id });
    const source = permalink(link.url);
    node.append(h('div', { class: 'f-link-origin' }, link.recipient ? 'Reply to ' + link.recipient : link.relation, source));
    const field = h('textarea', { rows: 3, 'aria-label': 'Suggested reply' });
    const note = h('span', { role: 'status' });
    const pendingText = old?.field && old.field.value !== old.original ? old.field.value : null;
    if (link.delivery) {
      node.append(h('h3', {}, ({ draft: 'Suggested reply', queued: 'Queued reply', sending: 'Sending reply', sent: 'Sent reply' })[link.delivery]));
      if (editable && link.delivery === 'draft') {
        field.value = pendingText ?? link.draft;
        if (pendingText !== null) note.textContent = 'The saved draft changed. Review your edit before queuing.';
        node.append(field);
      } else node.append(h('p', {}, link.draft));
      if (link.evidence_url) node.append(permalink(link.evidence_url, 'View evidence'));
      if (link.receipt_url) node.append(permalink(link.receipt_url, 'Open sent reply'));
    } else if (link.state === 'replied') node.append(h('p', {}, link.last_reply));
    else if (link.state === 'waiting') node.append(h('small', {}, 'Awaiting a reply'));
    if (editable && ['draft','queued'].includes(link.delivery)) {
      const queuing = link.delivery === 'draft';
      const button = h('button', { type: 'button', class: queuing ? 'f-queue' : null }, queuing ? 'Queue reply' : 'Return to draft');
      const enable = () => { button.disabled = queuing && !field.value.trim(); };
      enable();
      field.addEventListener('input', enable);
      let retry;
      button.addEventListener('click', async () => {
        const text = queuing ? field.value.trim() : null;
        if (!retry || retry.text !== text) retry = { key: randomKey(), text };
        button.disabled = true;
        field.readOnly = true;
        const current = request;
        try {
          const updated = await changeReply(boardId, link.id, {
            action: queuing ? 'queue' : 'release', revision: link.revision, ...(queuing ? { text } : {}),
          }, retry.key);
          if (current?.signal.aborted || !node.isConnected) return;
          node.replaceWith(card(updated, editable));
        } catch (error) {
          if (current?.signal.aborted || !node.isConnected) return;
          if (error.status === 412) {
            note.textContent = 'This reply changed. Reopen the request to review the latest version.';
          } else {
            note.textContent = error.status === 403 ? 'You need permission to manage this request.' : 'Could not confirm this change. Try again.';
            field.readOnly = false;
            enable();
          }
        }
      });
      node.append(h('div', { class: 'f-link-controls' }, button, note));
    }
    cards.set(link.id, { node, revision: link.revision, editable, field: editable && link.delivery === 'draft' ? field : null, original: link.draft });
    return node;
  }
  function forThread(thread, editable) {
    if (threadId !== thread.id) { clear(); threadId = thread.id; }
    const next = String(thread.revision) + '/' + editable;
    if (next === version) return root;
    version = next;
    request?.abort();
    const current = request = new AbortController();
    const path = '/v1/boards/' + encodeURIComponent(boardId) + '/links';
    (async () => {
      const links = [];
      let token;
      do {
        const page = await api('GET', path, { item: thread.id, page_token: token }, current.signal);
        links.push(...page.links);
        token = page.next_page_token;
      } while (token && !current.signal.aborted);
      if (current.signal.aborted) return;
      const nodes = links.map(link => card(link, editable));
      for (const id of cards.keys()) if (!links.some(l => l.id === id)) cards.delete(id);
      if (nodes.length !== root.children.length || nodes.some((n,i) => root.children[i] !== n)) root.replaceChildren(...nodes);
    })().catch(error => {
      if (current.signal.aborted) return;
      cards.clear();
      root.replaceChildren(h('p', { role: 'status' }, error.status === 403 || error.status === 404 ? 'Sources unavailable.' : 'Could not load sources. ',
        h('button', { type: 'button', onclick: () => { version = null; forThread(thread, editable); } }, 'Retry')));
    });
    return root;
  }
  return { forThread, clear };
}
