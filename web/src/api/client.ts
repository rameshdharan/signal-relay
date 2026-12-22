import type {
  Contact,
  Conversation,
  Message,
  ServerEvent,
  Session,
  SetupStatus,
  StagedLinkPreview,
  StagedUpload,
} from '../types';

export class APIError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (!(init.body instanceof FormData) && init.body && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }

  const resp = await fetch(path, {
    ...init,
    headers,
    credentials: 'same-origin',
  });

  if (!resp.ok) {
    let msg = resp.statusText;
    try {
      const data = await resp.json();
      if (data?.error) msg = data.error;
    } catch {
      // ignore parse error
    }
    throw new APIError(resp.status, msg);
  }
  return (await resp.json()) as T;
}

export const api = {
  health: () =>
    request<{ status: string; daemon_connected: boolean; password_set: boolean }>('/api/v1/health'),

  login: (password: string, label?: string) =>
    request<{ session: Session }>('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({ password, label }),
    }),

  me: () =>
    request<{ session: Session; daemon_connected: boolean; linked: boolean; account: string }>(
      '/api/v1/auth/me',
    ),

  logout: () => request<{ status: string }>('/api/v1/auth/logout', { method: 'POST' }),

  listSessions: () =>
    request<{ current_session_id: string; sessions: Session[] }>('/api/v1/auth/sessions'),

  deleteSession: (id: string) =>
    request<{ status: string }>(`/api/v1/auth/sessions/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  setupStatus: () => request<SetupStatus>('/api/v1/setup/status'),

  linkStart: () =>
    request<{ device_link_uri: string }>('/api/v1/setup/link/start', { method: 'POST' }),

  linkFinish: (deviceLinkUri: string, deviceName?: string) =>
    request<{ linked: boolean; account: string }>('/api/v1/setup/link/finish', {
      method: 'POST',
      body: JSON.stringify({ device_link_uri: deviceLinkUri, device_name: deviceName }),
    }),

  sync: () => request<{ status: string }>('/api/v1/sync', { method: 'POST' }),

  listConversations: (q = '', archived = false) => {
    const params = new URLSearchParams();
    if (q) params.set('q', q);
    if (archived) params.set('archived', '1');
    const qs = params.toString();
    return request<{ conversations: Conversation[] }>(
      `/api/v1/conversations${qs ? `?${qs}` : ''}`,
    );
  },

  createConversation: (payload: { phone_number?: string; contact_id?: string }) =>
    request<Conversation>('/api/v1/conversations', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  listConversationMembers: (conversationId: string) =>
    request<{ members: Contact[] }>(
      `/api/v1/conversations/${encodeURIComponent(conversationId)}/members`,
    ),

  listMessages: (conversationId: string, beforeTs = 0, limit = 50) => {
    const params = new URLSearchParams({ limit: String(limit) });
    if (beforeTs > 0) params.set('before_ts', String(beforeTs));
    return request<{ messages: Message[]; has_more: boolean }>(
      `/api/v1/conversations/${encodeURIComponent(conversationId)}/messages?${params.toString()}`,
    );
  },

  sendMessage: (
    conversationId: string,
    payload: {
      body: string;
      attachment_ids?: string[];
      quote_timestamp?: number;
      quote_author_id?: string;
      quote_body?: string;
      voice_note?: boolean;
      client_id?: string;
      mentions?: Array<{ start: number; length: number; recipient: string }>;
      preview?: {
        staged_id?: string;
        url: string;
        title: string;
        description?: string;
        site_name?: string;
        author_name?: string;
        oembed_type?: string;
      };
    },
  ) =>
    request<Message>(`/api/v1/conversations/${encodeURIComponent(conversationId)}/messages`, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  markRead: (conversationId: string, upToTs = 0) =>
    request<{ status: string }>(
      `/api/v1/conversations/${encodeURIComponent(conversationId)}/read`,
      {
        method: 'POST',
        body: JSON.stringify({ up_to_ts: upToTs }),
      },
    ),

  sendTyping: (conversationId: string, action: 'started' | 'stopped') =>
    request<{ status: string }>(
      `/api/v1/conversations/${encodeURIComponent(conversationId)}/typing`,
      {
        method: 'POST',
        body: JSON.stringify({ action }),
      },
    ),

  sendReaction: (messageId: number, emoji: string, remove = false) =>
    request<Message>(`/api/v1/messages/${messageId}/reactions`, {
      method: 'POST',
      body: JSON.stringify({ emoji, remove }),
    }),

  editMessage: (
    messageId: number,
    payload: {
      body: string;
      mentions?: Array<{ start: number; length: number; recipient: string }>;
    },
  ) =>
    request<Message>(`/api/v1/messages/${messageId}`, {
      method: 'PATCH',
      body: JSON.stringify(payload),
    }),

  deleteMessage: (messageId: number) =>
    request<Message>(`/api/v1/messages/${messageId}`, { method: 'DELETE' }),

  uploadAttachments: async (files: File[]): Promise<StagedUpload[]> => {
    const form = new FormData();
    for (const f of files) {
      form.append('file', f, f.name);
    }
    const res = await request<{ attachments: StagedUpload[] }>('/api/v1/attachments/upload', {
      method: 'POST',
      body: form,
    });
    return res.attachments;
  },

  attachmentUrl: (id: string, download = false) =>
    `/api/v1/attachments/${encodeURIComponent(id)}${download ? '?download=1' : ''}`,

  conversationAvatarUrl: (id: string) =>
    `/api/v1/avatars/conversations/${encodeURIComponent(id)}`,

  contactAvatarUrl: (id: string) =>
    `/api/v1/avatars/contacts/${encodeURIComponent(id)}`,

  fetchLinkPreview: (url: string) =>
    request<StagedLinkPreview>('/api/v1/link-preview', {
      method: 'POST',
      body: JSON.stringify({ url }),
    }),

  stagedPreviewImageUrl: (id: string) =>
    `/api/v1/link-preview/staged/${encodeURIComponent(id)}/image`,

  previewImageUrl: (id: string) =>
    `/api/v1/previews/${encodeURIComponent(id)}/image`,

  expandMessagePreview: (messageId: number, url?: string) =>
    request<Message>(`/api/v1/messages/${messageId}/expand-preview`, {
      method: 'POST',
      body: JSON.stringify({ url }),
    }),

  listContacts: () => request<{ contacts: Contact[] }>('/api/v1/contacts'),

  getEventsSince: (since: number, limit = 500) =>
    request<{ events: ServerEvent[]; latest_seq: number }>(
      `/api/v1/events?since=${since}&limit=${limit}`,
    ),

  getVapidKey: () => request<{ public_key: string }>('/api/v1/push/vapid-key'),

  subscribePush: (sub: PushSubscriptionJSON, hidePreview: boolean) =>
    request<{ status: string }>('/api/v1/push/subscribe', {
      method: 'POST',
      body: JSON.stringify({
        endpoint: sub.endpoint,
        keys: sub.keys,
        hide_preview: hidePreview,
      }),
    }),

  unsubscribePush: (endpoint: string) =>
    request<{ status: string }>('/api/v1/push/subscribe', {
      method: 'DELETE',
      body: JSON.stringify({ endpoint }),
    }),

  testPush: () =>
    request<{ sent: number; failed: number; errors?: string[] }>('/api/v1/push/test', {
      method: 'POST',
    }),
};
