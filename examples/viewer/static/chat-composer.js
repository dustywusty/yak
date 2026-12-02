import { h } from './skin-kit.js';
import { messageMentions } from './operator-ui.js';

// Threads need a title on the wire. Use the first line, as "yak post" does.
function threadTitle(text, limit) {
  const line = text.trim().split('\n', 1)[0].trim();
  const bytes = new TextEncoder().encode(line);
  if (bytes.length <= limit) return line;
  // A streaming decoder leaves an incomplete final UTF-8 character out.
  return new TextDecoder().decode(bytes.subarray(0, limit), { stream: true }).trimEnd();
}

export function createChatComposer(session, editor) {
  const rooms = new WeakMap();
  let visible, unresolved;
  const retry = h('button', { type: 'button', 'data-control': 'retry-send', onclick: () => {
    if (unresolved) deliver(unresolved);
  } }, 'Retry send');
  const recovery = h('div', { class: 't-send-recovery', role: 'status' });

  function notice(room, message) {
    room.status.textContent = message;
  }

  function update() {
    if (visible) {
      visible.send.disabled = !visible.field.value.trim() || !!session.pending.size || !session.active || session.ending;
      visible.send.hidden = unresolved?.room === visible;
    }
    if (!unresolved) { retry.remove(); recovery.remove(); return; }
    retry.disabled = unresolved.intent.busy;
    if (visible === unresolved.room && visible.form.isConnected) {
      recovery.remove();
      if (retry.parentNode !== visible.tools) visible.tools.append(retry);
    } else if (!recovery.isConnected) {
      recovery.replaceChildren('Delivery to #' + unresolved.channel + ' is unconfirmed. ', retry);
      document.getElementById('operator-session').append(recovery);
    }
  }

  async function deliver(pending) {
    const { intent, room, clear } = pending;
    if (intent.busy || intent.done || intent.generation !== session.generation || session.ending) return;
    notice(room, 'Sending…');
    try {
      await session.perform(intent);
      if (!intent.done || intent.generation !== session.generation) return;
      clear();
      notice(room, 'Sent.');
    } catch (error) {
      if (!session.active || session.ending || intent.generation !== session.generation) return;
      if ([0, 502, 503, 504].includes(error.status)) {
        unresolved = pending;
        notice(room, 'Delivery unconfirmed. Retry the original message.');
        update();
        return;
      }
      session.pending.delete(intent);
      notice(room, error.status === 404 ? 'This conversation is gone or hidden.' :
        'Couldn’t send. ' + (error.problem?.reason || error.message));
    }
    const returnFocus = document.activeElement === retry && room.form.isConnected;
    if (unresolved === pending) unresolved = null;
    update();
    if (returnFocus) room.field.focus({preventScroll: true});
  }

  function createRoom(field) {
    const send = h('button', { type: 'submit', 'data-control': 'compose' }, 'Send');
    const status = h('span', { class: 't-send-status', role: 'status' });
    const tools = h('div', { class: 't-compose-controls' }, send);
    const form = h('form', { class: 't-compose-box' }, field, tools);
    const hint = h('span', { class: 't-compose-hint' }, 'Shift+Enter for a new line');
    const target = h('span');
    const meta = h('div', { class: 't-compose-meta' }, target, status, hint);
    const element = h('div', { class: 't-composer' }, form, meta);
    const room = { field, send, status, tools, form, target, element };
    field.rows = 1;
    field.setAttribute('enterkeyhint', 'send');
    field.addEventListener('keydown', event => {
      if (event.key !== 'Enter' || event.shiftKey || event.ctrlKey || event.metaKey || event.altKey ||
          event.isComposing || event.keyCode === 229) return;
      event.preventDefault();
      if (!event.repeat) form.requestSubmit();
    });
    field.addEventListener('input', () => {
      if (!session.pending.size) notice(room, '');
      update();
    });
    form.addEventListener('submit', event => {
      event.preventDefault();
      const {board, channel, thread, actors, isCurrent} = room.destination;
      if (!form.isConnected || !isCurrent() || !session.active || session.ending || session.pending.size) return;
      const text = field.value;
      if (!text.trim()) return;
      const body = { text, mentions: messageMentions(text, actors.values()) };
      let path = '/v1/boards/' + encodeURIComponent(board) + '/threads';
      if (thread) path += '/' + encodeURIComponent(thread) + '/messages';
      else {
        body.channel = channel;
        body.title = threadTitle(text, session.server.limits?.max_title_bytes ?? 300);
        if (!body.title) { notice(room, 'The server’s title limit is too short for the first character.'); return; }
      }
      const clear = editor.submittedChatDraft(board, channel, thread);
      const intent = session.intent({kind: 'chat', steps: [{method: 'POST', path, body}]});
      field.focus({preventScroll: true});
      void deliver({intent, room, clear, channel});
    });
    return room;
  }

  function render(destination) {
    const {board, channel, thread} = destination;
    const field = editor.chatDraft(board, channel, thread);
    if (!rooms.has(field)) rooms.set(field, createRoom(field));
    const room = visible = rooms.get(field);
    room.destination = destination;
    room.target.textContent = destination.aggregate ? 'Posting in #' + channel : '';
    room.send.hidden = unresolved?.room === room;
    room.send.disabled = !field.value.trim() || !!session.pending.size || session.ending;
    return room.element;
  }

  return {render, update, clear() {
    visible = unresolved = null;
    retry.remove(); recovery.remove();
  }};
}
