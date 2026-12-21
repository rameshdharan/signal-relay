import { describe, expect, it } from 'vitest';
import {
  applyServerEvent,
  reconcileMessage,
  sortConversations,
  type ChatState,
} from './chatState';
import type { Conversation, Message } from '../types';

function makeConv(overrides: Partial<Conversation> = {}): Conversation {
  return {
    id: 'conv-1',
    type: 'direct',
    title: 'Alice',
    last_message_ts: 1000,
    unread_count: 0,
    muted: false,
    archived: false,
    updated_at: 1000,
    ...overrides,
  };
}

function makeMsg(overrides: Partial<Message> = {}): Message {
  return {
    id: 1,
    conversation_id: 'conv-1',
    signal_timestamp: 1000,
    sender_id: 'self',
    is_outgoing: true,
    body: 'hello',
    delivery_status: 'sent',
    is_deleted: false,
    created_at: 1000,
    ...overrides,
  };
}

describe('chatState', () => {
  it('reconciles optimistic message with server confirmation by client_id', () => {
    const optimistic = makeMsg({
      id: -100,
      signal_timestamp: 1500,
      delivery_status: 'sending',
      client_id: 'client-abc',
      body: 'hi there',
    });

    const confirmed = makeMsg({
      id: 42,
      signal_timestamp: 1505,
      delivery_status: 'sent',
      client_id: 'client-abc',
      body: 'hi there',
    });

    const result = reconcileMessage([optimistic], confirmed);
    expect(result).toHaveLength(1);
    expect(result[0].id).toBe(42);
    expect(result[0].delivery_status).toBe('sent');
    expect(result[0].signal_timestamp).toBe(1505);
  });

  it('deduplicates sync echo by (signal_timestamp, sender_id) and keeps chronological sort', () => {
    const m1 = makeMsg({ id: 1, signal_timestamp: 2000, sender_id: 'alice', body: 'second' });
    const m0 = makeMsg({ id: 2, signal_timestamp: 1000, sender_id: 'alice', body: 'first' });

    let list = reconcileMessage([m1], m0);
    expect(list.map((m) => m.body)).toEqual(['first', 'second']);

    // Echo of m1 with upgraded delivery status
    list = reconcileMessage(list, { ...m1, delivery_status: 'read' });
    expect(list).toHaveLength(2);
    expect(list[1].delivery_status).toBe('read');
  });

  it('sorts conversations by last_message_ts descending and updates unread count on read event', () => {
    const c1 = makeConv({ id: 'c1', last_message_ts: 1000, unread_count: 3 });
    const c2 = makeConv({ id: 'c2', last_message_ts: 3000, unread_count: 1 });

    expect(sortConversations([c1, c2]).map((c) => c.id)).toEqual(['c2', 'c1']);

    let state: ChatState = {
      conversations: sortConversations([c1, c2]),
      messagesByConv: {},
      hasMoreByConv: {},
    };

    // New message in c1 bubbles c1 above c2
    state = applyServerEvent(state, {
      seq: 1,
      type: 'message.created',
      data: makeMsg({ id: 10, conversation_id: 'c1', signal_timestamp: 5000, body: 'newer' }),
    });
    expect(state.conversations.map((c) => c.id)).toEqual(['c1', 'c2']);
    expect(state.conversations[0].last_message_body).toBe('newer');

    // Read event clears unread_count
    state = applyServerEvent(state, {
      seq: 2,
      type: 'conversation.read',
      data: { conversation_id: 'c1', unread_count: 0 },
    });
    expect(state.conversations[0].unread_count).toBe(0);

    // Reaction event attaches reactions to message
    state = applyServerEvent(state, {
      seq: 3,
      type: 'reaction.updated',
      data: {
        conversation_id: 'c1',
        message_id: 10,
        reactions: [{ message_id: 10, sender_id: 'alice', emoji: '🔥', created_at: 5001 }],
      },
    });
    expect(state.messagesByConv['c1'][0].reactions).toHaveLength(1);
    expect(state.messagesByConv['c1'][0].reactions?.[0].emoji).toBe('🔥');
  });
});
