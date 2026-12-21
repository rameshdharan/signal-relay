import type { Conversation, Message, Reaction, ServerEvent } from '../types';

export interface ChatState {
  conversations: Conversation[];
  messagesByConv: Record<string, Message[]>;
  hasMoreByConv: Record<string, boolean>;
}

export function sortConversations(list: Conversation[]): Conversation[] {
  return [...list].sort((a, b) => {
    if (b.last_message_ts !== a.last_message_ts) {
      return b.last_message_ts - a.last_message_ts;
    }
    return b.updated_at - a.updated_at;
  });
}

/**
 * Reconciles an incoming or server-confirmed message into a sorted message array.
 * Replaces optimistic pending message matching `client_id`, or updates existing message matching `id`
 * or `(signal_timestamp, sender_id)`.
 */
export function reconcileMessage(existing: Message[], incoming: Message): Message[] {
  let matched = false;
  const next = existing.map((m) => {
    const sameClient = incoming.client_id && m.client_id && m.client_id === incoming.client_id;
    const sameId = incoming.id > 0 && m.id === incoming.id;
    const sameSignalKey =
      incoming.signal_timestamp > 0 &&
      m.signal_timestamp === incoming.signal_timestamp &&
      m.sender_id === incoming.sender_id;

    if (sameClient || sameId || sameSignalKey) {
      matched = true;
      return {
        ...m,
        ...incoming,
        attachments: incoming.attachments ?? m.attachments,
        reactions: incoming.reactions ?? m.reactions,
        previews: incoming.previews ?? m.previews,
      };
    }
    return m;
  });

  if (!matched) {
    next.push(incoming);
  }

  next.sort((a, b) => {
    if (a.signal_timestamp !== b.signal_timestamp) {
      return a.signal_timestamp - b.signal_timestamp;
    }
    return a.id - b.id;
  });
  return next;
}

export function applyServerEvent(state: ChatState, ev: ServerEvent): ChatState {
  switch (ev.type) {
    case 'message.created':
    case 'message.updated': {
      const msg = ev.data as Message;
      if (!msg?.conversation_id) return state;
      const curMsgs = state.messagesByConv[msg.conversation_id] ?? [];
      const updatedMsgs = reconcileMessage(curMsgs, msg);
      const nextMsgsByConv = {
        ...state.messagesByConv,
        [msg.conversation_id]: updatedMsgs,
      };

      // Also update conversation summary if present
      let convFound = false;
      const nextConvs = state.conversations.map((c) => {
        if (c.id !== msg.conversation_id) return c;
        convFound = true;
        const isLatest = msg.signal_timestamp >= c.last_message_ts;
        return {
          ...c,
          last_message_id: isLatest ? msg.id : c.last_message_id,
          last_message_ts: Math.max(c.last_message_ts, msg.signal_timestamp),
          last_message_body: isLatest
            ? msg.is_deleted
              ? 'Message deleted'
              : msg.body || (msg.attachments?.length ? 'Attachment' : '')
            : c.last_message_body,
          last_message_outgoing: isLatest ? msg.is_outgoing : c.last_message_outgoing,
          updated_at: Math.max(c.updated_at, msg.created_at),
        };
      });

      return {
        ...state,
        conversations: convFound ? sortConversations(nextConvs) : state.conversations,
        messagesByConv: nextMsgsByConv,
      };
    }

    case 'conversation.updated': {
      const conv = ev.data as Conversation;
      if (!conv?.id) return state;
      const exists = state.conversations.some((c) => c.id === conv.id);
      const nextConvs = exists
        ? state.conversations.map((c) => (c.id === conv.id ? { ...c, ...conv } : c))
        : [...state.conversations, conv];
      return {
        ...state,
        conversations: sortConversations(nextConvs),
      };
    }

    case 'conversation.read': {
      const convId = ev.data?.conversation_id as string | undefined;
      if (!convId) return state;
      return {
        ...state,
        conversations: state.conversations.map((c) =>
          c.id === convId ? { ...c, unread_count: 0 } : c,
        ),
      };
    }

    case 'reaction.updated': {
      const convId = ev.data?.conversation_id as string | undefined;
      const msgId = ev.data?.message_id as number | undefined;
      const reactions = (ev.data?.reactions ?? []) as Reaction[];
      if (!convId || !msgId) return state;
      const curMsgs = state.messagesByConv[convId];
      if (!curMsgs) return state;
      return {
        ...state,
        messagesByConv: {
          ...state.messagesByConv,
          [convId]: curMsgs.map((m) => (m.id === msgId ? { ...m, reactions } : m)),
        },
      };
    }

    default:
      return state;
  }
}

export function formatRelativeTime(ts: number, now = Date.now()): string {
  if (!ts) return '';
  const d = new Date(ts);
  const diffMs = now - ts;
  if (diffMs < 60_000) return 'now';
  const sameDay = new Date(now).toDateString() === d.toDateString();
  if (sameDay) {
    return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
  }
  const days = Math.floor(diffMs / 86_400_000);
  if (days < 7) {
    return d.toLocaleDateString([], { weekday: 'short' });
  }
  return d.toLocaleDateString([], { month: 'short', day: 'numeric' });
}

export function formatMessageTime(ts: number): string {
  return new Date(ts).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
}

export function formatDateDivider(ts: number): string {
  const d = new Date(ts);
  const today = new Date();
  const yesterday = new Date(Date.now() - 86_400_000);
  if (d.toDateString() === today.toDateString()) return 'Today';
  if (d.toDateString() === yesterday.toDateString()) return 'Yesterday';
  return d.toLocaleDateString([], { weekday: 'long', month: 'short', day: 'numeric' });
}
