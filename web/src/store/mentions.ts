import type { Contact } from '../types';

export interface ActiveMentionQuery {
  /** UTF-16 index of the '@' character */
  start: number;
  /** UTF-16 index of the caret */
  end: number;
  /** Text typed after '@' up to the caret */
  query: string;
}

export interface SelectedMention {
  contactId: string;
  recipient: string;
  /** Inserted display token, e.g. "@Maya Lin" */
  label: string;
}

export interface OutboundMention {
  start: number;
  length: number;
  recipient: string;
}

export function contactDisplayName(c: Contact): string {
  return c.contact_name || c.profile_name || c.phone_number || c.username || c.id;
}

/**
 * Finds an active `@query` mention token immediately preceding `caret`.
 * Returns null if `@` is mid-word (e.g. an email address) or if the token
 * already ends with a completed inserted mention + space.
 */
export function findActiveMentionQuery(
  text: string,
  caret: number,
  completedLabels: string[] = [],
): ActiveMentionQuery | null {
  if (caret <= 0 || caret > text.length) return null;
  const before = text.slice(0, caret);

  // Scan back up to 40 chars for the nearest '@' with no newline in between
  const minIdx = Math.max(0, before.length - 40);
  let atIdx = -1;
  for (let i = before.length - 1; i >= minIdx; i--) {
    const ch = before[i];
    if (ch === '\n' || ch === '\r') return null;
    if (ch === '@') {
      // Must be at start of text or preceded by whitespace (ignore emails like foo@bar.com)
      if (i === 0 || /\s/.test(before[i - 1])) {
        atIdx = i;
      }
      break;
    }
  }
  if (atIdx === -1) return null;

  const token = before.slice(atIdx);
  // If the user already completed a mention here and typed a space after it, stop matching
  for (const label of completedLabels) {
    if (token.startsWith(label + ' ')) {
      return null;
    }
  }

  const query = token.slice(1);
  // Allow at most one space (e.g. "Maya L") so normal sentence typing after a space closes the popup
  const spaces = (query.match(/ /g) ?? []).length;
  if (spaces > 1 || query.startsWith(' ')) {
    return null;
  }

  return { start: atIdx, end: caret, query };
}

export function filterMentionCandidates(
  contacts: Contact[],
  query: string,
  limit = 6,
): Contact[] {
  const q = query.trim().toLowerCase();
  const eligible = contacts.filter((c) => !c.is_self);

  const scored: { contact: Contact; rank: number; name: string }[] = [];
  for (const c of eligible) {
    const name = contactDisplayName(c);
    const nameLower = name.toLowerCase();
    const profileLower = (c.profile_name || '').toLowerCase();
    const phoneLower = (c.phone_number || '').toLowerCase();
    const userLower = (c.username || '').toLowerCase();

    if (!q) {
      scored.push({ contact: c, rank: 1, name });
      continue;
    }

    if (nameLower.startsWith(q) || profileLower.startsWith(q)) {
      scored.push({ contact: c, rank: 0, name });
    } else if (
      nameLower.includes(q) ||
      profileLower.includes(q) ||
      phoneLower.includes(q) ||
      userLower.includes(q)
    ) {
      scored.push({ contact: c, rank: 1, name });
    }
  }

  scored.sort((a, b) => {
    if (a.rank !== b.rank) return a.rank - b.rank;
    return a.name.localeCompare(b.name);
  });

  return scored.slice(0, limit).map((s) => s.contact);
}

/**
 * Computes UTF-16 mention offsets in the trimmed outgoing message body.
 * JS string indices and lengths are natively UTF-16 code units, matching signal-cli's spec.
 */
export function buildOutboundMentions(
  body: string,
  selected: SelectedMention[],
): OutboundMention[] {
  if (!body || selected.length === 0) return [];

  // Deduplicate by label+recipient and sort longest label first to avoid partial collisions
  const unique = new Map<string, SelectedMention>();
  for (const m of selected) {
    unique.set(`${m.label}|${m.recipient}`, m);
  }
  const candidates = Array.from(unique.values()).sort(
    (a, b) => b.label.length - a.label.length,
  );

  const occupied: Array<[number, number]> = [];
  const results: OutboundMention[] = [];

  for (const m of candidates) {
    let searchFrom = 0;
    while (searchFrom < body.length) {
      const idx = body.indexOf(m.label, searchFrom);
      if (idx === -1) break;
      const end = idx + m.label.length;
      searchFrom = end;

      const overlaps = occupied.some(([s, e]) => idx < e && end > s);
      if (overlaps) continue;

      occupied.push([idx, end]);
      results.push({
        start: idx,
        length: m.label.length,
        recipient: m.recipient,
      });
    }
  }

  results.sort((a, b) => a.start - b.start);
  return results;
}
