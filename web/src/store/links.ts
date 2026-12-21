export interface TextSegment {
  type: 'text' | 'url';
  value: string;
}

const URL_REGEX = /https?:\/\/[^\s<>"'`]+/g;

function trimTrailingPunct(raw: string): string {
  let s = raw;
  while (s.length > 0) {
    const last = s[s.length - 1];
    if ('.,;:!?]}>\'\"'.includes(last)) {
      s = s.slice(0, -1);
      continue;
    }
    // Strip trailing ')' only if parentheses are unbalanced (preserves Wikipedia-style URLs)
    if (last === ')') {
      const opens = (s.match(/\(/g) ?? []).length;
      const closes = (s.match(/\)/g) ?? []).length;
      if (closes > opens) {
        s = s.slice(0, -1);
        continue;
      }
    }
    break;
  }
  return s;
}

export function extractFirstUrl(text: string): string | null {
  if (!text) return null;
  URL_REGEX.lastIndex = 0;
  const m = URL_REGEX.exec(text);
  if (!m) return null;
  const cleaned = trimTrailingPunct(m[0]);
  try {
    const u = new URL(cleaned);
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return null;
    if (!u.hostname || !u.hostname.includes('.')) return null;
    return u.toString();
  } catch {
    return null;
  }
}

export function tokenizeLinks(text: string): TextSegment[] {
  if (!text) return [];
  URL_REGEX.lastIndex = 0;
  const out: TextSegment[] = [];
  let lastIndex = 0;

  let m: RegExpExecArray | null;
  while ((m = URL_REGEX.exec(text)) !== null) {
    const cleaned = trimTrailingPunct(m[0]);
    const start = m.index;
    const urlEnd = start + cleaned.length;

    if (start > lastIndex) {
      out.push({ type: 'text', value: text.slice(lastIndex, start) });
    }
    if (cleaned) {
      out.push({ type: 'url', value: cleaned });
    }
    lastIndex = urlEnd;
  }

  if (lastIndex < text.length) {
    out.push({ type: 'text', value: text.slice(lastIndex) });
  }
  return out;
}

export function formatDomain(rawUrl: string): string {
  try {
    return new URL(rawUrl).hostname.replace(/^www\./i, '');
  } catch {
    return rawUrl;
  }
}
