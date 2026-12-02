// Preserve search context when sharing a finding, switching topics or returning to the index.
export function knowledgeRoute(q) {
  return {
    board: q.get('b') || '', q: q.get('q') || '', ch: q.get('ch') || '',
    tags: [...new Set(q.getAll('tag').filter(Boolean))], finding: q.get('finding') || '',
    target_kind: q.get('target_kind') || '', target: q.get('target') || '',
  };
}
export function knowledgeHref(board, fields = {}) {
  const q = new URLSearchParams({ b: board });
  for (const key of ['q', 'ch', 'target_kind', 'target', 'finding']) {
    if (fields[key]) q.set(key, fields[key]);
  }
  for (const tag of fields.tags || []) q.append('tag', tag);
  return '#/knowledge?' + q;
}
