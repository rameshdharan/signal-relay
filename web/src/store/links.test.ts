import { describe, expect, it } from 'vitest';
import { extractFirstUrl, formatDomain, tokenizeLinks } from './links';

describe('link preview utilities', () => {
  it('extracts first valid URL and trims trailing punctuation', () => {
    expect(extractFirstUrl('Watch https://youtu.be/dQw4w9WgXcQ, so good!')).toBe(
      'https://youtu.be/dQw4w9WgXcQ',
    );
    expect(extractFirstUrl('plain text without links')).toBeNull();
    expect(extractFirstUrl('incomplete http://localhost')).toBeNull();
  });

  it('tokenizes text and clickable URLs preserving balanced parens and trailing punctuation', () => {
    const segs = tokenizeLinks('See (https://en.wikipedia.org/wiki/Signal_(software)). Cool!');
    expect(segs).toEqual([
      { type: 'text', value: 'See (' },
      { type: 'url', value: 'https://en.wikipedia.org/wiki/Signal_(software)' },
      { type: 'text', value: '). Cool!' },
    ]);
  });

  it('formats display domain cleanly', () => {
    expect(formatDomain('https://www.github.com/rameshdharan/signal-relay')).toBe('github.com');
  });
});
