import { describe, expect, it } from 'vitest';
import type { Contact } from '../types';
import {
  buildOutboundMentions,
  filterMentionCandidates,
  findActiveMentionQuery,
} from './mentions';

const CONTACTS: Contact[] = [
  { id: 'self', profile_name: 'Me', contact_name: 'Me', is_self: true, updated_at: 0 },
  {
    id: 'u1',
    phone_number: '+15551111111',
    profile_name: 'Maya',
    contact_name: 'Maya Lin',
    is_self: false,
    updated_at: 0,
  },
  {
    id: 'u2',
    phone_number: '+15552222222',
    profile_name: 'Marcus',
    contact_name: 'Marcus Rivera',
    is_self: false,
    updated_at: 0,
  },
  {
    id: 'u3',
    phone_number: '+15553333333',
    profile_name: 'Elena',
    contact_name: 'Elena Park',
    is_self: false,
    updated_at: 0,
  },
];

describe('mentions helpers', () => {
  it('detects active @ query at start or after whitespace, ignoring emails', () => {
    expect(findActiveMentionQuery('@ma', 3)).toEqual({ start: 0, end: 3, query: 'ma' });
    expect(findActiveMentionQuery('Hey @Maya L', 11)).toEqual({
      start: 4,
      end: 11,
      query: 'Maya L',
    });
    expect(findActiveMentionQuery('email foo@bar', 13)).toBeNull();
    expect(findActiveMentionQuery('Hey @Maya Lin hello', 19, ['@Maya Lin'])).toBeNull();
  });

  it('filters candidates excluding self and ranks prefix matches first', () => {
    const res = filterMentionCandidates(CONTACTS, 'ma');
    expect(res.map((c) => c.id)).toEqual(['u2', 'u1']); // Marcus, Maya alphabetical
    const emptyQuery = filterMentionCandidates(CONTACTS, '');
    expect(emptyQuery.some((c) => c.is_self)).toBe(false);
    expect(emptyQuery).toHaveLength(3);
  });

  it('computes accurate UTF-16 code unit offsets even after surrogate-pair emojis', () => {
    // '👋' is 2 UTF-16 code units, space is 1 -> '@Maya Lin' starts at index 3
    const body = '👋 @Maya Lin and @Elena Park!';
    const out = buildOutboundMentions(body, [
      { contactId: 'u1', recipient: '+15551111111', label: '@Maya Lin' },
      { contactId: 'u3', recipient: '+15553333333', label: '@Elena Park' },
    ]);
    expect(out).toEqual([
      { start: 3, length: 9, recipient: '+15551111111' },
      { start: 17, length: 11, recipient: '+15553333333' },
    ]);
  });
});
