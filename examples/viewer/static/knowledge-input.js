// Accept the same typed references as the CLI, as well as links copied from this board.
export async function readReferences(text, board, threadTask) {
  const links = [];
  for (const value of text.split(/\r?\n/).map(s => s.trim()).filter(Boolean)) {
    const typed = /^(task|thread|message|finding|channel|url):(.+)$/i.exec(value);
    if (typed) { links.push({ kind: typed[1].toLowerCase(), target: typed[2].trim() }); continue; }
    if (value.startsWith('#') && !value.startsWith('#/')) {
      links.push({ kind: 'channel', target: value.slice(1) }); continue;
    }
    let url;
    if (/^https?:\/\//i.test(value) || value.startsWith('#/')) {
      try { url = new URL(value, location.href); } catch { /* Report the invalid reference below. */ }
    }
    if (!url || !url.hostname || url.username || url.password) throw new Error('Enter a board link, an HTTP(S) URL or a typed reference on each line.');
    if (url.origin === location.origin && url.pathname === location.pathname && url.hash.startsWith('#/')) {
      const [path, params] = url.hash.slice(1).split('?');
      const q = new URLSearchParams(params);
      const chat = /^\/b\/([^/]+)$/.exec(path);
      const id = chat ? decodeURIComponent(chat[1]) : q.get('b');
      if (id !== board) throw new Error('Choose a reference from the same board.');
      let link;
      if (path === '/knowledge' && q.get('finding')) link = { kind: 'finding', target: q.get('finding') };
      if (chat || path === '/forum') {
        if (q.get('m')) link = { kind: 'message', target: q.get('m') };
        else if (q.get('task')) link = { kind: 'task', target: q.get('task') };
        else if (q.get('t') && q.get('section') === 'task') link = { kind: 'task', target: await threadTask(q.get('t')) };
        else if (q.get('t')) link = { kind: 'thread', target: q.get('t') };
        else if (q.get('ch')) link = { kind: 'channel', target: q.get('ch') };
      }
      if (!link?.target) throw new Error('Open a finding, task, channel, thread or post before copying its link.');
      links.push(link);
    } else links.push({ kind: 'url', target: url.href });
  }
  return links;
}
