// Edits of a set of named values that other people may be changing too: only
// what was changed here is kept, on top of whatever is saved now.
type Values = Record<string, string>;
export type Edits = Record<string, { from?: string; to?: string }>; // undefined: not set

// editsOf notes how next differs from saved. A name edited before keeps the
// value that edit started from.
export function editsOf(saved: Values, next: Values, before: Edits = {}): Edits {
  const out: Edits = {};
  for (const k of new Set([...Object.keys(saved), ...Object.keys(next)])) {
    if (saved[k] !== next[k]) out[k] = { from: before[k] ? before[k].from : saved[k], to: next[k] };
  }
  return out;
}

export function applyEdits(saved: Values, edits: Edits): Values {
  const out = { ...saved };
  for (const [k, e] of Object.entries(edits)) {
    if (e.to === undefined) delete out[k];
    else out[k] = e.to;
  }
  return out;
}

// overwritten lists the edited names that someone else has changed as well.
export const overwritten = (saved: Values, edits: Edits) =>
  Object.keys(edits).filter((k) => saved[k] !== edits[k].from && saved[k] !== edits[k].to).sort();
