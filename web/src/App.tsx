import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { MessageSquare } from 'lucide-react';
import { api, APIError } from './api/client';
import { RealtimeClient } from './api/ws';
import {
  applyServerEvent,
  reconcileMessage,
  sortConversations,
  type ChatState,
} from './store/chatState';
import {
  clearOfflineCache,
  loadCachedConversations,
  loadCachedMessages,
  saveCachedConversations,
  saveCachedMessages,
} from './store/idb';
import { useTheme } from './store/theme';
import type {
  Contact,
  Message,
  SetupStatus,
  StagedLinkPreview,
  StagedUpload,
  TypingEvent,
} from './types';
import { LoginScreen } from './components/LoginScreen';
import { SetupWizard } from './components/SetupWizard';
import { ConversationList } from './components/ConversationList';
import { MessageThread } from './components/MessageThread';
import { Composer } from './components/Composer';
import { SettingsModal } from './components/SettingsModal';

type AuthPhase = 'loading' | 'unauthenticated' | 'setup' | 'ready';

export function App() {
  const { mode: themeMode, resolved: resolvedTheme, setMode: setThemeMode, toggleLightDark } =
    useTheme();
  const [phase, setPhase] = useState<AuthPhase>('loading');
  const [setupStatus, setSetupStatus] = useState<SetupStatus>({
    daemon_connected: false,
    linked: false,
    account: '',
    device_name: 'SignalRelay',
  });
  const [wsConnected, setWsConnected] = useState(false);
  const [syncing, setSyncing] = useState(false);
  const [showSettings, setShowSettings] = useState(false);

  const [chatState, setChatState] = useState<ChatState>({
    conversations: [],
    messagesByConv: {},
    hasMoreByConv: {},
  });
  const [contacts, setContacts] = useState<Contact[]>([]);
  const [groupMembersByConv, setGroupMembersByConv] = useState<Record<string, Contact[]>>({});
  const [selectedConvId, setSelectedConvId] = useState<string | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [replyTo, setReplyTo] = useState<Message | null>(null);
  const [editingMsg, setEditingMsg] = useState<Message | null>(null);
  const [typingByConv, setTypingByConv] = useState<Record<string, TypingEvent[]>>({});

  const wsRef = useRef<RealtimeClient | null>(null);
  const selectedConvRef = useRef<string | null>(null);
  selectedConvRef.current = selectedConvId;

  const selfContact = useMemo(() => contacts.find((c) => c.is_self), [contacts]);
  const selfId = selfContact?.id || setupStatus.account;

  const loadWorkspaceData = useCallback(async () => {
    // Hydrate instantly from IndexedDB offline cache first
    const cachedConvs = await loadCachedConversations();
    if (cachedConvs.length > 0) {
      setChatState((prev) =>
        prev.conversations.length === 0
          ? { ...prev, conversations: sortConversations(cachedConvs) }
          : prev,
      );
    }

    const [convRes, contactRes] = await Promise.all([
      api.listConversations(),
      api.listContacts(),
    ]);
    const sorted = sortConversations(convRes.conversations);
    setChatState((prev) => ({ ...prev, conversations: sorted }));
    setContacts(contactRes.contacts);
    void saveCachedConversations(sorted);

    // Check URL deep link (?chat=<id>)
    const params = new URLSearchParams(window.location.search);
    const chatParam = params.get('chat');
    if (chatParam && sorted.some((c) => c.id === chatParam)) {
      setSelectedConvId(chatParam);
    }
  }, []);

  const bootstrap = useCallback(async () => {
    try {
      const me = await api.me();
      const status = await api.setupStatus();
      setSetupStatus(status);
      if (!me.linked && !status.linked) {
        setPhase('setup');
      } else {
        setPhase('ready');
        await loadWorkspaceData();
      }
    } catch (err) {
      if (err instanceof APIError && err.status === 401) {
        setPhase('unauthenticated');
      } else {
        setPhase('unauthenticated');
      }
    }
  }, [loadWorkspaceData]);

  useEffect(() => {
    void bootstrap();
  }, [bootstrap]);

  // Adjust root height only when a mobile software keyboard shrinks visualViewport
  useEffect(() => {
    const vv = window.visualViewport;
    if (!vv) return;
    const syncViewport = () => {
      const keyboardOpen = window.innerHeight - vv.height > 120;
      if (keyboardOpen) {
        document.documentElement.style.setProperty('--vvh', `${vv.height}px`);
      } else {
        document.documentElement.style.removeProperty('--vvh');
      }
    };
    vv.addEventListener('resize', syncViewport);
    return () => {
      vv.removeEventListener('resize', syncViewport);
      document.documentElement.style.removeProperty('--vvh');
    };
  }, []);

  // WebSocket lifecycle when authenticated & ready
  useEffect(() => {
    if (phase !== 'ready') return;

    const client = new RealtimeClient({
      onStatusChange: setWsConnected,
      onEvent: (ev) => {
        if (ev.type === 'daemon.status') {
          setSetupStatus((prev) => ({
            ...prev,
            daemon_connected: Boolean(ev.data?.connected),
            account: ev.data?.account || prev.account,
          }));
          return;
        }
        if (ev.type === 'typing') {
          const t = ev.data as TypingEvent;
          if (!t?.conversation_id) return;
          setTypingByConv((prev) => {
            const list = (prev[t.conversation_id] ?? []).filter((x) => x.sender_id !== t.sender_id);
            if (t.action === 'STARTED') {
              list.push(t);
            }
            return { ...prev, [t.conversation_id]: list };
          });
          return;
        }

        setChatState((prev) => {
          const next = applyServerEvent(prev, ev);
          // Auto-mark read if user is actively viewing this conversation and window is focused
          if (
            ev.type === 'message.created' &&
            ev.data?.conversation_id === selectedConvRef.current &&
            !ev.data?.is_outgoing &&
            document.visibilityState === 'visible'
          ) {
            void api.markRead(ev.data.conversation_id, ev.data.signal_timestamp).catch(() => {});
          }
          return next;
        });
      },
    });

    wsRef.current = client;
    client.start();

    return () => {
      client.stop();
      wsRef.current = null;
    };
  }, [phase]);

  // Keep any existing browser Web Push subscription synced with the current server session
  useEffect(() => {
    if (phase !== 'ready') return;
    if (!('serviceWorker' in navigator) || !('PushManager' in window)) return;
    navigator.serviceWorker.ready
      .then((reg) => reg.pushManager.getSubscription())
      .then((sub) => {
        if (sub) {
          void api.subscribePush(sub.toJSON(), false).catch(() => {});
        }
      })
      .catch(() => {});
  }, [phase]);

  // Listen for Service Worker notification click deep-links
  useEffect(() => {
    if (!('serviceWorker' in navigator)) return;
    const handler = (ev: MessageEvent) => {
      if (ev.data?.type === 'OPEN_CONVERSATION' && ev.data.conversationId) {
        setSelectedConvId(ev.data.conversationId);
      }
    };
    navigator.serviceWorker.addEventListener('message', handler);
    return () => navigator.serviceWorker.removeEventListener('message', handler);
  }, []);

  // Load messages & mark read when selecting a conversation
  useEffect(() => {
    if (!selectedConvId || phase !== 'ready') {
      wsRef.current?.setFocusedConversation('');
      return;
    }

    setReplyTo(null);
    setEditingMsg(null);
    wsRef.current?.setFocusedConversation(selectedConvId);

    let cancelled = false;
    (async () => {
      const cached = await loadCachedMessages(selectedConvId);
      if (!cancelled && cached.length > 0) {
        setChatState((prev) =>
          prev.messagesByConv[selectedConvId]?.length
            ? prev
            : {
                ...prev,
                messagesByConv: { ...prev.messagesByConv, [selectedConvId]: cached },
              },
        );
      }

      try {
        const res = await api.listMessages(selectedConvId, 0, 50);
        if (cancelled) return;
        setChatState((prev) => ({
          ...prev,
          messagesByConv: { ...prev.messagesByConv, [selectedConvId]: res.messages },
          hasMoreByConv: { ...prev.hasMoreByConv, [selectedConvId]: res.has_more },
        }));
        void saveCachedMessages(selectedConvId, res.messages);

        const conv = chatState.conversations.find((c) => c.id === selectedConvId);
        if (conv && conv.type === 'group') {
          api
            .listConversationMembers(selectedConvId)
            .then((mRes) => {
              if (!cancelled && mRes.members.length > 0) {
                setGroupMembersByConv((prev) => ({ ...prev, [selectedConvId]: mRes.members }));
              }
            })
            .catch(() => {});
        }
        if (conv && conv.unread_count > 0) {
          void api.markRead(selectedConvId).catch(() => {});
        }
      } catch {
        // Keep cached messages visible if offline
      }
    })();

    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedConvId, phase]);

  // Sync window visibility with WebSocket focus so push notifications fire when backgrounded
  useEffect(() => {
    const onVis = () => {
      if (document.visibilityState === 'visible' && selectedConvRef.current) {
        wsRef.current?.setFocusedConversation(selectedConvRef.current);
      } else {
        wsRef.current?.setFocusedConversation('');
      }
    };
    document.addEventListener('visibilitychange', onVis);
    return () => document.removeEventListener('visibilitychange', onVis);
  }, []);

  const handleLoadMore = async () => {
    if (!selectedConvId || loadingMore) return;
    const existing = chatState.messagesByConv[selectedConvId] ?? [];
    if (existing.length === 0) return;
    const oldestTs = existing[0].signal_timestamp;

    setLoadingMore(true);
    try {
      const res = await api.listMessages(selectedConvId, oldestTs, 50);
      setChatState((prev) => {
        const cur = prev.messagesByConv[selectedConvId] ?? [];
        let merged = cur;
        for (const m of res.messages) {
          merged = reconcileMessage(merged, m);
        }
        return {
          ...prev,
          messagesByConv: { ...prev.messagesByConv, [selectedConvId]: merged },
          hasMoreByConv: { ...prev.hasMoreByConv, [selectedConvId]: res.has_more },
        };
      });
    } finally {
      setLoadingMore(false);
    }
  };

  const handleSendMessage = async ({
    body,
    uploads,
    voiceNote,
    replyTo: replyMsg,
    mentions,
    preview,
  }: {
    body: string;
    uploads: StagedUpload[];
    voiceNote?: boolean;
    replyTo: Message | null;
    mentions?: Array<{ start: number; length: number; recipient: string }>;
    preview?: StagedLinkPreview | null;
  }) => {
    if (!selectedConvId) return;
    const clientId = `c-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
    const now = Date.now();

    // Optimistic insert
    const optimistic: Message = {
      id: -now,
      conversation_id: selectedConvId,
      signal_timestamp: now,
      sender_id: selfId,
      is_outgoing: true,
      body,
      quote_timestamp: replyMsg?.signal_timestamp,
      quote_author_id: replyMsg?.sender_id,
      quote_author_name: replyMsg?.is_outgoing
        ? 'You'
        : replyMsg?.sender_name || replyMsg?.sender_id,
      quote_body: replyMsg?.body,
      delivery_status: 'sending',
      is_deleted: false,
      client_id: clientId,
      created_at: now,
    };

    setChatState((prev) => ({
      ...prev,
      messagesByConv: {
        ...prev.messagesByConv,
        [selectedConvId]: reconcileMessage(prev.messagesByConv[selectedConvId] ?? [], optimistic),
      },
    }));

    try {
      const persisted = await api.sendMessage(selectedConvId, {
        body,
        attachment_ids: uploads.map((u) => u.id),
        quote_timestamp: replyMsg?.signal_timestamp,
        quote_author_id: replyMsg?.sender_id,
        quote_body: replyMsg?.body,
        voice_note: voiceNote,
        client_id: clientId,
        mentions,
        preview: preview
          ? {
              staged_id: preview.id,
              url: preview.url,
              title: preview.title,
              description: preview.description,
              site_name: preview.site_name,
              author_name: preview.author_name,
              oembed_type: preview.oembed_type,
            }
          : undefined,
      });
      setChatState((prev) => {
        const nextMsgs = reconcileMessage(prev.messagesByConv[selectedConvId] ?? [], persisted);
        void saveCachedMessages(selectedConvId, nextMsgs);
        return {
          ...prev,
          messagesByConv: { ...prev.messagesByConv, [selectedConvId]: nextMsgs },
        };
      });
    } catch (err) {
      setChatState((prev) => ({
        ...prev,
        messagesByConv: {
          ...prev.messagesByConv,
          [selectedConvId]: (prev.messagesByConv[selectedConvId] ?? []).map((m) =>
            m.client_id === clientId ? { ...m, delivery_status: 'failed' } : m,
          ),
        },
      }));
      throw err;
    }
  };

  const handleExpandPreview = async (msg: Message) => {
    const updated = await api.expandMessagePreview(msg.id);
    setChatState((prev) => ({
      ...prev,
      messagesByConv: {
        ...prev.messagesByConv,
        [msg.conversation_id]: reconcileMessage(
          prev.messagesByConv[msg.conversation_id] ?? [],
          updated,
        ),
      },
    }));
  };

  const handleReact = async (msg: Message, emoji: string, remove: boolean) => {
    try {
      const updated = await api.sendReaction(msg.id, emoji, remove);
      setChatState((prev) => ({
        ...prev,
        messagesByConv: {
          ...prev.messagesByConv,
          [msg.conversation_id]: reconcileMessage(
            prev.messagesByConv[msg.conversation_id] ?? [],
            updated,
          ),
        },
      }));
    } catch {
      // ignore
    }
  };

  const handleEditMessage = async (
    msg: Message,
    body: string,
    mentions?: Array<{ start: number; length: number; recipient: string }>,
  ) => {
    const updated = await api.editMessage(msg.id, { body, mentions });
    setChatState((prev) => {
      const nextMsgs = reconcileMessage(prev.messagesByConv[msg.conversation_id] ?? [], updated);
      void saveCachedMessages(msg.conversation_id, nextMsgs);
      return {
        ...prev,
        messagesByConv: {
          ...prev.messagesByConv,
          [msg.conversation_id]: nextMsgs,
        },
      };
    });
    setEditingMsg(null);
  };

  const handleDelete = async (msg: Message) => {
    if (!window.confirm('Delete this message for everyone?')) return;
    try {
      const updated = await api.deleteMessage(msg.id);
      setChatState((prev) => ({
        ...prev,
        messagesByConv: {
          ...prev.messagesByConv,
          [msg.conversation_id]: reconcileMessage(
            prev.messagesByConv[msg.conversation_id] ?? [],
            updated,
          ),
        },
      }));
    } catch {
      // ignore
    }
  };

  const handleCreateConversation = async (payload: {
    phone_number?: string;
    contact_id?: string;
  }) => {
    const conv = await api.createConversation(payload);
    setChatState((prev) => {
      const exists = prev.conversations.some((c) => c.id === conv.id);
      const list = exists
        ? prev.conversations.map((c) => (c.id === conv.id ? conv : c))
        : [conv, ...prev.conversations];
      return { ...prev, conversations: sortConversations(list) };
    });
    setSelectedConvId(conv.id);
  };

  const handleSync = async () => {
    setSyncing(true);
    try {
      await api.sync();
      await loadWorkspaceData();
    } finally {
      setSyncing(false);
    }
  };

  const handleLogout = async () => {
    wsRef.current?.stop();
    await api.logout().catch(() => {});
    await clearOfflineCache();
    setShowSettings(false);
    setSelectedConvId(null);
    setChatState({ conversations: [], messagesByConv: {}, hasMoreByConv: {} });
    setPhase('unauthenticated');
  };

  if (phase === 'loading') {
    return (
      <div className="flex h-full w-full items-center justify-center bg-white text-sm text-slate-500 dark:bg-[#121318] dark:text-slate-400">
        Connecting to SignalRelay...
      </div>
    );
  }

  if (phase === 'unauthenticated') {
    return (
      <LoginScreen
        resolvedTheme={resolvedTheme}
        onToggleTheme={toggleLightDark}
        onLoggedIn={() => void bootstrap()}
      />
    );
  }

  if (phase === 'setup') {
    return (
      <SetupWizard
        status={setupStatus}
        onLinked={() => void bootstrap()}
        onLogout={() => void handleLogout()}
      />
    );
  }

  const selectedConv = chatState.conversations.find((c) => c.id === selectedConvId) ?? null;
  const activeMessages = selectedConvId ? chatState.messagesByConv[selectedConvId] ?? [] : [];
  const activeHasMore = selectedConvId ? chatState.hasMoreByConv[selectedConvId] ?? false : false;

  return (
    <div className="flex h-full w-full overflow-hidden bg-white text-slate-900 dark:bg-[#121318] dark:text-slate-100">
      {/* Sidebar: full width on mobile when no chat selected, fixed 340px on desktop */}
      <div
        className={`${
          selectedConv ? 'hidden md:flex' : 'flex'
        } h-full w-full shrink-0 flex-col md:w-80 lg:w-96`}
      >
        <ConversationList
          conversations={chatState.conversations}
          contacts={contacts}
          selectedId={selectedConvId}
          typingByConv={typingByConv}
          wsConnected={wsConnected}
          daemonConnected={setupStatus.daemon_connected}
          syncing={syncing}
          resolvedTheme={resolvedTheme}
          onToggleTheme={toggleLightDark}
          onSelect={setSelectedConvId}
          onCreateConversation={handleCreateConversation}
          onSync={() => void handleSync()}
          onOpenSettings={() => setShowSettings(true)}
        />
      </div>

      {/* Main Chat Area */}
      <div
        className={`${
          selectedConv ? 'flex' : 'hidden md:flex'
        } min-w-0 flex-1 flex-col`}
      >
        {selectedConv ? (
          <>
            <MessageThread
              conversation={selectedConv}
              messages={activeMessages}
              hasMore={activeHasMore}
              loadingMore={loadingMore}
              typers={typingByConv[selectedConv.id] ?? []}
              selfId={selfId}
              editingMessageId={editingMsg?.id ?? null}
              onBack={() => setSelectedConvId(null)}
              onLoadMore={() => void handleLoadMore()}
              onReply={(m) => {
                setEditingMsg(null);
                setReplyTo(m);
              }}
              onEdit={(m) => {
                setReplyTo(null);
                setEditingMsg(m);
              }}
              onReact={(m, emoji, remove) => void handleReact(m, emoji, remove)}
              onDelete={(m) => void handleDelete(m)}
              onExpandPreview={handleExpandPreview}
            />
            <Composer
              conversationId={selectedConv.id}
              mentionContacts={
                selectedConv.type === 'group' && groupMembersByConv[selectedConv.id]?.length
                  ? groupMembersByConv[selectedConv.id]
                  : contacts
              }
              replyTo={replyTo}
              editingMessage={editingMsg}
              disabled={!setupStatus.daemon_connected}
              onClearReply={() => setReplyTo(null)}
              onCancelEdit={() => setEditingMsg(null)}
              onSaveEdit={handleEditMessage}
              onSend={handleSendMessage}
            />
          </>
        ) : (
          <div className="flex h-full flex-col items-center justify-center p-8 text-center text-slate-500">
            <div className="mb-4 flex h-16 w-16 items-center justify-center rounded-2xl bg-slate-100 text-blue-600 ring-1 ring-slate-200 dark:bg-[#1b1d24] dark:text-blue-500 dark:ring-slate-800">
              <MessageSquare className="h-8 w-8" />
            </div>
            <h2 className="text-base font-medium text-slate-800 dark:text-slate-200">
              Select a conversation
            </h2>
            <p className="mt-1 max-w-xs text-xs text-slate-500">
              Messages sync in real time with your phone and Signal Desktop through your macOS host.
            </p>
          </div>
        )}
      </div>

      {showSettings && (
        <SettingsModal
          account={setupStatus.account}
          themeMode={themeMode}
          onChangeTheme={setThemeMode}
          onClose={() => setShowSettings(false)}
          onSync={handleSync}
          onLogout={() => void handleLogout()}
        />
      )}
    </div>
  );
}

export default App;
