import { useState } from 'react';
import { Moon, Plus, RefreshCw, Search, Settings, Sun, X } from 'lucide-react';
import type { Contact, Conversation, TypingEvent } from '../types';
import { api } from '../api/client';
import { formatRelativeTime } from '../store/chatState';
import type { ResolvedTheme } from '../store/theme';
import { Avatar } from './Avatar';

interface ConversationListProps {
  conversations: Conversation[];
  contacts: Contact[];
  selectedId: string | null;
  typingByConv: Record<string, TypingEvent[]>;
  wsConnected: boolean;
  daemonConnected: boolean;
  syncing: boolean;
  resolvedTheme: ResolvedTheme;
  onToggleTheme: () => void;
  onSelect: (id: string) => void;
  onCreateConversation: (payload: { phone_number?: string; contact_id?: string }) => Promise<void>;
  onSync: () => void;
  onOpenSettings: () => void;
}

export function ConversationList({
  conversations,
  contacts,
  selectedId,
  typingByConv,
  wsConnected,
  daemonConnected,
  syncing,
  resolvedTheme,
  onToggleTheme,
  onSelect,
  onCreateConversation,
  onSync,
  onOpenSettings,
}: ConversationListProps) {
  const [search, setSearch] = useState('');
  const [showNewChat, setShowNewChat] = useState(false);
  const [phoneInput, setPhoneInput] = useState('');
  const [contactFilter, setContactFilter] = useState('');
  const [creating, setCreating] = useState(false);
  const [createErr, setCreateErr] = useState('');

  const filtered = search.trim()
    ? conversations.filter((c) => {
        const q = search.toLowerCase();
        return (
          c.title.toLowerCase().includes(q) ||
          (c.peer_phone ?? '').toLowerCase().includes(q) ||
          (c.last_message_body ?? '').toLowerCase().includes(q)
        );
      })
    : conversations;

  const filteredContacts = contacts.filter((ct) => {
    if (!contactFilter.trim()) return true;
    const q = contactFilter.toLowerCase();
    return (
      ct.contact_name.toLowerCase().includes(q) ||
      ct.profile_name.toLowerCase().includes(q) ||
      (ct.phone_number ?? '').toLowerCase().includes(q)
    );
  });

  const handleStartDirect = async (payload: { phone_number?: string; contact_id?: string }) => {
    setCreateErr('');
    setCreating(true);
    try {
      await onCreateConversation(payload);
      setShowNewChat(false);
      setPhoneInput('');
      setContactFilter('');
    } catch (err) {
      setCreateErr(err instanceof Error ? err.message : 'Failed to start conversation');
    } finally {
      setCreating(false);
    }
  };

  return (
    <div className="flex h-full flex-col border-r border-slate-200 bg-[#f6f7f9] dark:border-slate-800/80 dark:bg-[#16181f]">
      {/* Header */}
      <div className="safe-top flex items-center justify-between gap-2 border-b border-slate-200 px-4 py-3 dark:border-slate-800/80">
        <div className="flex items-center gap-2.5">
          <h1 className="text-base font-semibold tracking-tight text-slate-900 dark:text-white">
            SignalRelay
          </h1>
          <span
            title={
              !wsConnected
                ? 'Reconnecting to server...'
                : daemonConnected
                  ? 'Connected to Signal'
                  : 'signal-cli daemon offline'
            }
            className={`inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-[11px] font-medium ${
              wsConnected && daemonConnected
                ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-400'
                : 'bg-amber-500/15 text-amber-700 dark:text-amber-300'
            }`}
          >
            <span
              className={`h-1.5 w-1.5 rounded-full ${
                wsConnected && daemonConnected ? 'bg-emerald-500 dark:bg-emerald-400' : 'bg-amber-500 dark:bg-amber-400'
              }`}
            />
            {wsConnected && daemonConnected ? 'Live' : wsConnected ? 'Daemon offline' : 'Offline'}
          </span>
        </div>

        <div className="flex items-center gap-0.5">
          <button
            onClick={onToggleTheme}
            title={resolvedTheme === 'dark' ? 'Switch to light mode' : 'Switch to dark mode'}
            className="rounded-lg p-2 text-slate-500 transition hover:bg-slate-200/70 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
          >
            {resolvedTheme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
          </button>
          <button
            onClick={onSync}
            disabled={syncing}
            title="Sync contacts & groups"
            className="rounded-lg p-2 text-slate-500 transition hover:bg-slate-200/70 hover:text-slate-900 disabled:opacity-50 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
          >
            <RefreshCw className={`h-4 w-4 ${syncing ? 'animate-spin' : ''}`} />
          </button>
          <button
            onClick={() => setShowNewChat(true)}
            title="New chat"
            className="rounded-lg p-2 text-slate-500 transition hover:bg-slate-200/70 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
          >
            <Plus className="h-4 w-4" />
          </button>
          <button
            onClick={onOpenSettings}
            title="Settings"
            className="rounded-lg p-2 text-slate-500 transition hover:bg-slate-200/70 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
          >
            <Settings className="h-4 w-4" />
          </button>
        </div>
      </div>

      {/* Search */}
      <div className="px-3 py-2.5">
        <div className="relative">
          <Search className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-slate-400 dark:text-slate-500" />
          <input
            type="text"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Search conversations..."
            className="w-full rounded-xl border border-slate-200 bg-white py-2 pr-3 pl-9 text-sm text-slate-900 placeholder-slate-400 outline-none focus:border-blue-500/60 dark:border-slate-800 dark:bg-[#121318] dark:text-slate-100 dark:placeholder-slate-500"
          />
        </div>
      </div>

      {/* Conversation List */}
      <div className="safe-bottom flex-1 overflow-y-auto px-2">
        {filtered.length === 0 ? (
          <div className="px-4 py-12 text-center text-sm text-slate-500">
            {search ? 'No matching conversations' : 'No conversations yet. Click + to start a chat.'}
          </div>
        ) : (
          filtered.map((conv) => {
            const active = conv.id === selectedId;
            const typers = typingByConv[conv.id] ?? [];
            const isTyping = typers.length > 0;
            const preview = isTyping
              ? conv.type === 'group'
                ? `${typers[0].sender_name || 'Someone'} is typing...`
                : 'typing...'
              : conv.last_message_body
                ? `${conv.last_message_outgoing ? 'You: ' : ''}${conv.last_message_body}`
                : conv.last_message_ts > 0
                  ? `${conv.last_message_outgoing ? 'You: ' : ''}Attachment`
                  : conv.peer_phone || 'No messages yet';

            return (
              <button
                key={conv.id}
                onClick={() => onSelect(conv.id)}
                className={`mb-1 flex w-full items-center gap-3 rounded-xl px-3 py-2.5 text-left transition ${
                  active
                    ? 'bg-blue-50 ring-1 ring-blue-200 dark:bg-blue-600/20 dark:ring-blue-500/30'
                    : 'hover:bg-slate-200/60 dark:hover:bg-slate-800/60'
                }`}
              >
                <Avatar
                  id={conv.id}
                  name={conv.title}
                  type={conv.type}
                  avatarUrl={conv.has_avatar ? api.conversationAvatarUrl(conv.id) : undefined}
                />
                <div className="min-w-0 flex-1">
                  <div className="flex items-center justify-between gap-2">
                    <span className="truncate text-sm font-medium text-slate-900 dark:text-slate-100">
                      {conv.title}
                    </span>
                    <span className="shrink-0 text-[11px] text-slate-400 dark:text-slate-500">
                      {formatRelativeTime(conv.last_message_ts)}
                    </span>
                  </div>
                  <div className="mt-0.5 flex items-center justify-between gap-2">
                    <span
                      className={`truncate text-xs ${
                        isTyping
                          ? 'font-medium text-blue-600 dark:text-blue-400'
                          : conv.unread_count > 0
                            ? 'font-medium text-slate-800 dark:text-slate-200'
                            : 'text-slate-500 dark:text-slate-400'
                      }`}
                    >
                      {preview}
                    </span>
                    {conv.unread_count > 0 && (
                      <span className="flex h-5 min-w-5 shrink-0 items-center justify-center rounded-full bg-[#2c6bed] px-1.5 text-[11px] font-semibold text-white">
                        {conv.unread_count > 99 ? '99+' : conv.unread_count}
                      </span>
                    )}
                  </div>
                </div>
              </button>
            );
          })
        )}
      </div>

      {/* New Chat Modal */}
      {showNewChat && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 px-4 pt-[calc(1rem+env(safe-area-inset-top,0px))] pb-[calc(1rem+env(safe-area-inset-bottom,0px))] backdrop-blur-xs dark:bg-black/70">
          <div className="flex max-h-full w-full max-w-md flex-col rounded-2xl border border-slate-200 bg-white shadow-2xl dark:border-slate-800 dark:bg-[#1b1d24]">
            <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4 dark:border-slate-800">
              <h2 className="text-base font-semibold text-slate-900 dark:text-white">
                New Conversation
              </h2>
              <button
                onClick={() => setShowNewChat(false)}
                className="rounded-lg p-1 text-slate-500 hover:bg-slate-100 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            <div className="space-y-4 p-5">
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  if (phoneInput.trim()) {
                    void handleStartDirect({ phone_number: phoneInput.trim() });
                  }
                }}
                className="flex gap-2"
              >
                <input
                  type="tel"
                  value={phoneInput}
                  onChange={(e) => setPhoneInput(e.target.value)}
                  placeholder="Phone number (e.g. +15551234567)"
                  className="flex-1 rounded-xl border border-slate-300 bg-[#f6f7f9] px-3.5 py-2 text-sm text-slate-900 placeholder-slate-400 outline-none focus:border-blue-500 focus:bg-white dark:border-slate-700 dark:bg-[#121318] dark:text-white dark:placeholder-slate-500"
                />
                <button
                  type="submit"
                  disabled={creating || !phoneInput.trim()}
                  className="rounded-xl bg-[#2c6bed] px-4 py-2 text-sm font-medium text-white hover:bg-blue-600 disabled:opacity-50"
                >
                  Chat
                </button>
              </form>

              {createErr && <p className="text-xs text-rose-600 dark:text-rose-400">{createErr}</p>}

              <div className="border-t border-slate-200 pt-3 dark:border-slate-800">
                <input
                  type="text"
                  value={contactFilter}
                  onChange={(e) => setContactFilter(e.target.value)}
                  placeholder="Filter synced contacts..."
                  className="mb-2.5 w-full rounded-xl border border-slate-200 bg-[#f6f7f9] px-3 py-1.5 text-xs text-slate-900 placeholder-slate-400 outline-none focus:border-blue-500/60 focus:bg-white dark:border-slate-800 dark:bg-[#121318] dark:text-white dark:placeholder-slate-500"
                />
                <div className="max-h-60 space-y-1 overflow-y-auto">
                  {filteredContacts.map((ct) => {
                    const name = ct.contact_name || ct.profile_name || ct.phone_number || ct.id;
                    return (
                      <button
                        key={ct.id}
                        disabled={creating}
                        onClick={() => void handleStartDirect({ contact_id: ct.id })}
                        className="flex w-full items-center gap-3 rounded-xl px-2.5 py-2 text-left hover:bg-slate-100 dark:hover:bg-slate-800/70"
                      >
                        <Avatar
                          id={ct.id}
                          name={name}
                          type={ct.is_self ? 'note_to_self' : 'direct'}
                          avatarUrl={ct.has_avatar ? api.contactAvatarUrl(ct.id) : undefined}
                          size="sm"
                        />
                        <div className="min-w-0 flex-1">
                          <div className="truncate text-sm font-medium text-slate-900 dark:text-slate-100">
                            {ct.is_self ? 'Note to Self' : name}
                          </div>
                          {ct.phone_number && (
                            <div className="truncate text-xs text-slate-500 dark:text-slate-400">
                              {ct.phone_number}
                            </div>
                          )}
                        </div>
                      </button>
                    );
                  })}
                  {filteredContacts.length === 0 && (
                    <div className="py-6 text-center text-xs text-slate-500">
                      No contacts found.
                    </div>
                  )}
                </div>
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
