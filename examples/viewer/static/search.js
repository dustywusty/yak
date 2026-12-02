// Page search shared by the list views. Matching follows the server q
// parameter (spec/protocol.md, List search): lowercase words, and every word
// must occur in at least one field. The viewer also matches actor handles and
// display names, which it can resolve from the board store.
import { h } from './skin-kit.js';

export const searchWords = (q) => (q || '').toLowerCase().split(/\s+/).filter(Boolean);

export function matchWords(words, fields) {
  if (!words.length) return true;
  const text = fields.filter((f) => f != null && f !== '').join('\n').toLowerCase();
  return words.every((w) => text.includes(w));
}

function actorFields(st, id) {
  if (!id) return [];
  const a = st.actor(id);
  return [id, a?.handle, a?.handle && '@' + a.handle, a?.display_name];
}

const labelFields = (labels) => Object.entries(labels || {}).map(([k, v]) => (v === '' ? k : `${k}:${v}`));

export function taskFields(st, t) {
  return [t.title, t.id, st.num(t.id), t.thread_id, t.channel_path, '#' + t.channel_path, t.state,
    ...actorFields(st, t.owner_actor_id), ...actorFields(st, t.assignee_actor_id), ...actorFields(st, t.current_claim?.actor_id),
    ...labelFields(st.labels(t)), t.block?.reason, t.outcome?.summary, t.outcome?.reason];
}

export function threadFields(st, t) {
  const task = t.task_id && st.S.tasks.get(t.task_id);
  const opening = st.S.msgs.get(t.id)?.get(t.root_message_id);
  return [t.title, t.id, t.channel_path, '#' + t.channel_path, ...actorFields(st, t.created_by_actor_id), t.task_id,
    task && st.num(task.id), task?.state, ...labelFields(t.labels), opening && !opening.deleted ? opening.text : ''];
}

export const matchTask = (st, words, t) => matchWords(words, taskFields(st, t));
export const matchThread = (st, words, t) => matchWords(words, threadFields(st, t));

// A search box: live input, Escape clears it, "/" elsewhere on the page focuses it.
export function searchBox({ label, value = '', onInput, className = 'v-search', control }) {
  const input = h('input', { type: 'search', class: className, placeholder: label, 'aria-label': label, value,
    autocomplete: 'off', spellcheck: 'false', 'data-page-search': '', 'data-control': control || null,
    oninput: (e) => onInput(e.target.value),
    onkeydown: (e) => {
      if (e.key !== 'Escape' || !e.target.value) return;
      e.preventDefault();
      e.stopPropagation();
      e.target.value = '';
      onInput('');
    } });
  return input;
}

// Write changed hash query parameters without a hashchange, so typing keeps
// focus while the address stays shareable.
export function replaceHashParams(changes) {
  const [path] = location.hash.split('?', 1);
  const query = new URLSearchParams(location.hash.slice(path.length + 1));
  for (const [key, value] of Object.entries(changes)) {
    if (value) query.set(key, value);
    else query.delete(key);
  }
  const qs = query.toString();
  history.replaceState(history.state, '', path + (qs ? '?' + qs : ''));
}

// Keep a re-rendered search box focused with the same caret.
export function rememberSearchFocus(scope) {
  const active = document.activeElement;
  if (!active?.matches?.('input[data-page-search]') || !scope.contains(active)) return () => {};
  const label = active.getAttribute('aria-label'), range = [active.selectionStart, active.selectionEnd];
  return () => {
    const next = [...scope.querySelectorAll('input[data-page-search]')].find((e) => e.getAttribute('aria-label') === label);
    if (!next || next === document.activeElement) return;
    next.focus({ preventScroll: true });
    next.setSelectionRange(...range);
  };
}

const typing = (el) => el?.closest?.('input, textarea, select, [contenteditable=""], [contenteditable="true"], dialog');
document.addEventListener('keydown', (e) => {
  if (e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey || e.defaultPrevented || typing(e.target) || document.querySelector(':modal')) return;
  const box = [...document.querySelectorAll('input[data-page-search]')].find((el) => el.checkVisibility());
  if (!box) return;
  e.preventDefault();
  box.focus();
  box.select();
});
