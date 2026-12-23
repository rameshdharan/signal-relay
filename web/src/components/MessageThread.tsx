import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import {
  ArrowLeft,
  Check,
  CheckCheck,
  ChevronDown,
  ChevronUp,
  Clock,
  Copy,
  Download,
  ExternalLink,
  FileText,
  Link2,
  Loader2,
  Pencil,
  Reply,
  Smile,
  Trash2,
  X,
  AlertCircle,
} from 'lucide-react';
import type { Attachment, Conversation, LinkPreview, Message, TypingEvent } from '../types';
import { api } from '../api/client';
import { formatDateDivider, formatMessageTime } from '../store/chatState';
import { extractFirstUrl, formatDomain, tokenizeLinks } from '../store/links';
import { Avatar } from './Avatar';

const QUICK_REACTIONS = ['❤️', '👍', '😂', '😮', '😢', '🔥'];

interface MessageThreadProps {
  conversation: Conversation;
  messages: Message[];
  hasMore: boolean;
  loadingMore: boolean;
  typers: TypingEvent[];
  selfId: string;
  editingMessageId?: number | null;
  onBack: () => void;
  onLoadMore: () => void;
  onReply: (msg: Message) => void;
  onEdit: (msg: Message) => void;
  onReact: (msg: Message, emoji: string, remove: boolean) => void;
  onDelete: (msg: Message) => void;
  onExpandPreview: (msg: Message) => Promise<void>;
}

export function MessageThread({
  conversation,
  messages,
  hasMore,
  loadingMore,
  typers,
  selfId,
  editingMessageId,
  onBack,
  onLoadMore,
  onReply,
  onEdit,
  onReact,
  onDelete,
  onExpandPreview,
}: MessageThreadProps) {
  const scrollRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const bottomRef = useRef<HTMLDivElement>(null);
  const prevLastMsgIdRef = useRef<number>(0);
  const needsInitialScrollRef = useRef<boolean>(true);
  const stickToBottomRef = useRef<boolean>(true);
  const loadingMoreRef = useRef<boolean>(false);
  loadingMoreRef.current = loadingMore;

  const [pickerMsgId, setPickerMsgId] = useState<number | null>(null);
  const [actionSheetMsgId, setActionSheetMsgId] = useState<number | null>(null);
  const [lightboxAtt, setLightboxAtt] = useState<Attachment | null>(null);
  const [highlightedTs, setHighlightedTs] = useState<number | null>(null);
  const [expandingIds, setExpandingIds] = useState<Record<number, boolean>>({});
  const [failedExpandIds, setFailedExpandIds] = useState<Record<number, boolean>>({});

  const longPressTimerRef = useRef<number | null>(null);
  const touchStartRef = useRef<{ x: number; y: number } | null>(null);
  const longPressFiredRef = useRef<boolean>(false);

  const clearLongPress = () => {
    if (longPressTimerRef.current !== null) {
      window.clearTimeout(longPressTimerRef.current);
      longPressTimerRef.current = null;
    }
    touchStartRef.current = null;
  };

  const handleBubbleTouchStart = (e: React.TouchEvent, msg: Message) => {
    if (msg.is_deleted || msg.id <= 0 || e.touches.length !== 1) return;
    const target = e.target as HTMLElement | null;
    if (target?.closest('a, audio, video')) return;

    clearLongPress();
    longPressFiredRef.current = false;
    const touch = e.touches[0];
    touchStartRef.current = { x: touch.clientX, y: touch.clientY };
    longPressTimerRef.current = window.setTimeout(() => {
      longPressTimerRef.current = null;
      longPressFiredRef.current = true;
      window.getSelection?.()?.removeAllRanges();
      setPickerMsgId(null);
      setActionSheetMsgId(msg.id);
      if (typeof navigator !== 'undefined' && typeof navigator.vibrate === 'function') {
        navigator.vibrate(10);
      }
    }, 400);
  };

  const handleBubbleTouchMove = (e: React.TouchEvent) => {
    if (!touchStartRef.current || e.touches.length !== 1) {
      clearLongPress();
      return;
    }
    const touch = e.touches[0];
    const dx = Math.abs(touch.clientX - touchStartRef.current.x);
    const dy = Math.abs(touch.clientY - touchStartRef.current.y);
    if (dx > 10 || dy > 10) {
      clearLongPress();
    }
  };

  const handleBubbleTouchEnd = (e: React.TouchEvent) => {
    clearLongPress();
    if (longPressFiredRef.current) {
      e.preventDefault();
      longPressFiredRef.current = false;
    }
  };

  // Close mobile action sheet on conversation change or unmount
  useEffect(() => {
    setActionSheetMsgId(null);
    return () => clearLongPress();
  }, [conversation.id]);

  // Close mobile action sheet on Escape key
  useEffect(() => {
    if (actionSheetMsgId === null) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setActionSheetMsgId(null);
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [actionSheetMsgId]);

  const actionSheetMsg =
    actionSheetMsgId !== null
      ? messages.find((m) => m.id === actionSheetMsgId && !m.is_deleted) ?? null
      : null;

  // Reset scroll state whenever switching to a different conversation
  useLayoutEffect(() => {
    needsInitialScrollRef.current = true;
    stickToBottomRef.current = true;
    prevLastMsgIdRef.current = 0;
  }, [conversation.id]);

  // Snap to bottom when a conversation's messages first load, or smoothly scroll on new messages
  useLayoutEffect(() => {
    const el = scrollRef.current;
    if (!el || messages.length === 0) return;

    const lastId = messages[messages.length - 1].id;
    const newLatestMsg = lastId !== prevLastMsgIdRef.current;

    if (needsInitialScrollRef.current) {
      needsInitialScrollRef.current = false;
      stickToBottomRef.current = true;
      el.scrollTop = el.scrollHeight;
      requestAnimationFrame(() => {
        if (scrollRef.current && stickToBottomRef.current) {
          scrollRef.current.scrollTop = scrollRef.current.scrollHeight;
        }
      });
    } else if (newLatestMsg && stickToBottomRef.current) {
      bottomRef.current?.scrollIntoView({ behavior: 'smooth' });
    }

    prevLastMsgIdRef.current = lastId;
  }, [conversation.id, messages]);

  // Keep pinned to bottom as images / link previews finish loading and expand content height
  useEffect(() => {
    const contentEl = contentRef.current;
    if (!contentEl || typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(() => {
      if (stickToBottomRef.current && !loadingMoreRef.current && scrollRef.current) {
        scrollRef.current.scrollTop = scrollRef.current.scrollHeight;
      }
    });
    ro.observe(contentEl);
    return () => ro.disconnect();
  }, [conversation.id]);

  const jumpToTimestamp = (ts: number) => {
    const target = document.getElementById(`msg-ts-${ts}`);
    if (target) {
      target.scrollIntoView({ behavior: 'smooth', block: 'center' });
      setHighlightedTs(ts);
      window.setTimeout(() => setHighlightedTs(null), 1800);
    }
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-white dark:bg-[#121318]">
      {/* Header */}
      <div className="safe-top flex items-center gap-3 border-b border-slate-200 bg-[#f6f7f9] px-4 py-3 dark:border-slate-800/80 dark:bg-[#16181f]">
        <button
          onClick={onBack}
          className="rounded-lg p-1.5 text-slate-500 hover:bg-slate-200 hover:text-slate-900 md:hidden dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
          aria-label="Back to conversations"
        >
          <ArrowLeft className="h-5 w-5" />
        </button>
        <Avatar
          id={conversation.id}
          name={conversation.title}
          type={conversation.type}
          avatarUrl={conversation.has_avatar ? api.conversationAvatarUrl(conversation.id) : undefined}
        />
        <div className="min-w-0 flex-1">
          <h2 className="truncate text-sm font-semibold text-slate-900 dark:text-white">
            {conversation.title}
          </h2>
          <p className="truncate text-xs text-slate-500 dark:text-slate-400">
            {typers.length > 0
              ? conversation.type === 'group'
                ? `${typers.map((t) => t.sender_name || 'Someone').join(', ')} typing...`
                : 'typing...'
              : conversation.type === 'group'
                ? 'Group conversation'
                : conversation.type === 'note_to_self'
                  ? 'Personal encrypted notes'
                  : conversation.peer_phone || 'Signal direct chat'}
          </p>
        </div>
      </div>

      {/* Messages Scroll Area */}
      <div
        ref={scrollRef}
        onClick={() => setPickerMsgId(null)}
        onScroll={() => {
          const el = scrollRef.current;
          if (!el || needsInitialScrollRef.current) return;
          stickToBottomRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 120;
        }}
        className="flex-1 overflow-y-auto px-4 py-4"
      >
        {hasMore && (
          <div className="mb-4 flex justify-center">
            <button
              onClick={onLoadMore}
              disabled={loadingMore}
              className="rounded-full border border-slate-300 bg-slate-100 px-4 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-200 disabled:opacity-50 dark:border-slate-700 dark:bg-[#1b1d24] dark:text-slate-300 dark:hover:bg-slate-800"
            >
              {loadingMore ? 'Loading...' : 'Load older messages'}
            </button>
          </div>
        )}

        {messages.length === 0 && (
          <div className="py-16 text-center text-sm text-slate-500">
            No messages yet. Say hello!
          </div>
        )}

        <div ref={contentRef} className="mx-auto flex max-w-3xl flex-col gap-1.5">
          {messages.map((msg, idx) => {
            const prev = idx > 0 ? messages[idx - 1] : null;
            const prevDay = prev ? new Date(prev.signal_timestamp).toDateString() : '';
            const curDay = new Date(msg.signal_timestamp).toDateString();
            const showDateDivider = curDay !== prevDay;
            const showSenderName =
              conversation.type === 'group' &&
              !msg.is_outgoing &&
              (!prev || prev.sender_id !== msg.sender_id || showDateDivider);

            // Group reactions by emoji
            const groupedRx = new Map<string, { count: number; mine: boolean }>();
            for (const rx of msg.reactions ?? []) {
              const cur = groupedRx.get(rx.emoji) ?? { count: 0, mine: false };
              cur.count++;
              if (rx.sender_id === selfId) cur.mine = true;
              groupedRx.set(rx.emoji, cur);
            }

            const isHighlighted = highlightedTs === msg.signal_timestamp;

            return (
              <div key={msg.client_id || msg.id} id={`msg-ts-${msg.signal_timestamp}`}>
                {showDateDivider && (
                  <div className="my-4 flex justify-center">
                    <span className="rounded-full bg-slate-100 px-3 py-1 text-[11px] font-medium text-slate-500 dark:bg-slate-800/80 dark:text-slate-400">
                      {formatDateDivider(msg.signal_timestamp)}
                    </span>
                  </div>
                )}

                <div
                  className={`group flex items-end gap-2 ${
                    msg.is_outgoing ? 'justify-end' : 'justify-start'
                  }`}
                >
                  {!msg.is_outgoing && conversation.type === 'group' && (
                    <div className="w-8 shrink-0">
                      {showSenderName && (
                        <Avatar
                          id={msg.sender_id}
                          name={msg.sender_name || msg.sender_id}
                          avatarUrl={
                            msg.sender_has_avatar ? api.contactAvatarUrl(msg.sender_id) : undefined
                          }
                          size="sm"
                        />
                      )}
                    </div>
                  )}

                  <div
                    className={`relative max-w-[82%] sm:max-w-[70%] ${
                      msg.is_outgoing ? 'items-end' : 'items-start'
                    } flex flex-col`}
                  >
                    {showSenderName && (
                      <span className="mb-1 ml-1 text-[11px] font-medium text-slate-500 dark:text-slate-400">
                        {msg.sender_name || msg.sender_id}
                      </span>
                    )}

                    <div className="relative flex items-center gap-1.5">
                      {/* Hover Actions (left side for outgoing) */}
                      {msg.is_outgoing && !msg.is_deleted && msg.id > 0 && (
                        <MessageActions
                          isOutgoing
                          onReply={() => onReply(msg)}
                          onEdit={msg.body ? () => onEdit(msg) : undefined}
                          onTogglePicker={(e) => {
                            e.stopPropagation();
                            setPickerMsgId(pickerMsgId === msg.id ? null : msg.id);
                          }}
                          onDelete={() => onDelete(msg)}
                        />
                      )}

                      {/* Bubble */}
                      <div
                        onTouchStart={(e) => handleBubbleTouchStart(e, msg)}
                        onTouchMove={handleBubbleTouchMove}
                        onTouchEnd={handleBubbleTouchEnd}
                        onTouchCancel={clearLongPress}
                        className={`touch-bubble rounded-2xl px-3.5 py-2 text-sm shadow-xs transition-all ${
                          msg.is_deleted
                            ? 'border border-slate-300 bg-slate-100 text-slate-500 italic dark:border-slate-700/70 dark:bg-slate-900/50 dark:text-slate-500'
                            : msg.is_outgoing
                              ? 'bg-[#2c6bed] text-white'
                              : 'bg-[#e9ecf2] text-slate-900 dark:bg-[#232630] dark:text-slate-100'
                        } ${
                          isHighlighted
                            ? 'ring-2 ring-amber-400'
                            : editingMessageId === msg.id || actionSheetMsgId === msg.id
                              ? 'ring-2 ring-blue-300 dark:ring-blue-400'
                              : ''
                        }`}
                      >
                        {/* Reply Quote Block */}
                        {!msg.is_deleted && msg.quote_timestamp && (
                          <button
                            type="button"
                            onClick={() => jumpToTimestamp(msg.quote_timestamp!)}
                            className={`mb-2 block w-full rounded-lg border-l-2 px-2.5 py-1.5 text-left text-xs ${
                              msg.is_outgoing
                                ? 'border-white/70 bg-black/20 text-blue-100'
                                : 'border-blue-500 bg-black/5 text-slate-700 dark:border-blue-400 dark:bg-black/25 dark:text-slate-300'
                            }`}
                          >
                            <div className="truncate font-semibold opacity-90">
                              {msg.quote_author_id === selfId
                                ? 'You'
                                : msg.quote_author_name ||
                                  messages.find((m) => m.signal_timestamp === msg.quote_timestamp)
                                    ?.sender_name ||
                                  msg.quote_author_id ||
                                  'Reply'}
                            </div>
                            <div className="line-clamp-2 opacity-80">
                              {msg.quote_body || 'Original message'}
                            </div>
                          </button>
                        )}

                        {/* Attachments */}
                        {!msg.is_deleted && msg.attachments && msg.attachments.length > 0 && (
                          <div className="mb-1.5 space-y-2">
                            {msg.attachments.map((att) => (
                              <AttachmentView
                                key={att.id}
                                attachment={att}
                                isOutgoing={msg.is_outgoing}
                                onPreview={() => setLightboxAtt(att)}
                              />
                            ))}
                          </div>
                        )}

                        {/* Message Body */}
                        {msg.is_deleted ? (
                          <span>This message was deleted</span>
                        ) : (
                          msg.body && (
                            <p className="break-words whitespace-pre-wrap leading-relaxed">
                              {tokenizeLinks(msg.body).map((seg, si) =>
                                seg.type === 'url' ? (
                                  <a
                                    key={si}
                                    href={seg.value}
                                    target="_blank"
                                    rel="noopener noreferrer"
                                    className={`underline underline-offset-2 break-all ${
                                      msg.is_outgoing
                                        ? 'text-blue-100 hover:text-white'
                                        : 'text-blue-600 hover:text-blue-700 dark:text-blue-400 dark:hover:text-blue-300'
                                    }`}
                                  >
                                    {seg.value}
                                  </a>
                                ) : (
                                  <span key={si}>{seg.value}</span>
                                ),
                              )}
                            </p>
                          )
                        )}

                        {/* Rich Expandable Link Previews (oEmbed / OpenGraph) */}
                        {!msg.is_deleted && msg.previews && msg.previews.length > 0 && (
                          <div className="mt-2 space-y-2">
                            {msg.previews.map((pv) => (
                              <LinkPreviewCard
                                key={pv.id}
                                preview={pv}
                                isOutgoing={msg.is_outgoing}
                              />
                            ))}
                          </div>
                        )}

                        {/* On-demand Link Preview expansion for messages with URLs lacking a stored preview */}
                        {!msg.is_deleted &&
                          msg.id > 0 &&
                          (!msg.previews || msg.previews.length === 0) &&
                          !failedExpandIds[msg.id] &&
                          extractFirstUrl(msg.body) && (
                            <button
                              type="button"
                              disabled={Boolean(expandingIds[msg.id])}
                              onClick={async () => {
                                setExpandingIds((p) => ({ ...p, [msg.id]: true }));
                                try {
                                  await onExpandPreview(msg);
                                } catch {
                                  setFailedExpandIds((p) => ({ ...p, [msg.id]: true }));
                                } finally {
                                  setExpandingIds((p) => ({ ...p, [msg.id]: false }));
                                }
                              }}
                              className={`mt-2 inline-flex items-center gap-1.5 rounded-lg px-2 py-1 text-[11px] font-medium transition ${
                                msg.is_outgoing
                                  ? 'bg-black/20 text-blue-100 hover:bg-black/30'
                                  : 'bg-black/5 text-slate-600 hover:bg-black/10 dark:bg-black/25 dark:text-slate-300 dark:hover:bg-black/40'
                              }`}
                            >
                              {expandingIds[msg.id] ? (
                                <Loader2 className="h-3 w-3 animate-spin" />
                              ) : (
                                <Link2 className="h-3 w-3" />
                              )}
                              {expandingIds[msg.id] ? 'Expanding preview...' : 'Expand link preview'}
                            </button>
                          )}

                        {/* Footer: Edited tag, Timestamp & Delivery Status */}
                        <div
                          className={`mt-1 flex items-center justify-end gap-1 text-[10px] ${
                            msg.is_outgoing && !msg.is_deleted
                              ? 'text-blue-100/85'
                              : 'text-slate-500 dark:text-slate-400'
                          }`}
                        >
                          {msg.is_edited && !msg.is_deleted && (
                            <>
                              <span className="italic opacity-85">Edited</span>
                              <span className="opacity-60">·</span>
                            </>
                          )}
                          <span>{formatMessageTime(msg.signal_timestamp)}</span>
                          {msg.is_outgoing && !msg.is_deleted && (
                            <ReceiptIcon status={msg.delivery_status} />
                          )}
                        </div>
                      </div>

                      {/* Hover Actions (right side for incoming) */}
                      {!msg.is_outgoing && !msg.is_deleted && msg.id > 0 && (
                        <MessageActions
                          isOutgoing={false}
                          onReply={() => onReply(msg)}
                          onTogglePicker={(e) => {
                            e.stopPropagation();
                            setPickerMsgId(pickerMsgId === msg.id ? null : msg.id);
                          }}
                        />
                      )}

                      {/* Quick Emoji Picker Popover */}
                      {pickerMsgId === msg.id && (
                        <div
                          onClick={(e) => e.stopPropagation()}
                          className={`absolute -top-11 z-20 flex items-center gap-1 rounded-full border border-slate-200 bg-white px-2 py-1 shadow-xl dark:border-slate-700 dark:bg-[#1b1d24] ${
                            msg.is_outgoing ? 'right-0' : 'left-0'
                          }`}
                        >
                          {QUICK_REACTIONS.map((emoji) => {
                            const mine = groupedRx.get(emoji)?.mine ?? false;
                            return (
                              <button
                                key={emoji}
                                onClick={() => {
                                  onReact(msg, emoji, mine);
                                  setPickerMsgId(null);
                                }}
                                className={`rounded-full p-1 text-base transition hover:scale-125 ${
                                  mine ? 'bg-blue-500/20 dark:bg-blue-500/30' : ''
                                }`}
                              >
                                {emoji}
                              </button>
                            );
                          })}
                        </div>
                      )}
                    </div>

                    {/* Reaction Chips */}
                    {groupedRx.size > 0 && (
                      <div className="mt-1 flex flex-wrap gap-1 px-1">
                        {Array.from(groupedRx.entries()).map(([emoji, info]) => (
                          <button
                            key={emoji}
                            onClick={() => onReact(msg, emoji, info.mine)}
                            className={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-xs transition ${
                              info.mine
                                ? 'border-blue-400 bg-blue-50 text-blue-700 dark:border-blue-500/60 dark:bg-blue-500/20 dark:text-blue-200'
                                : 'border-slate-200 bg-white text-slate-700 hover:border-slate-300 dark:border-slate-700 dark:bg-[#1b1d24] dark:text-slate-200 dark:hover:border-slate-600'
                            }`}
                          >
                            <span>{emoji}</span>
                            {info.count > 1 && <span className="text-[10px]">{info.count}</span>}
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                </div>
              </div>
            );
          })}

          {/* Live Typing Indicator Bubble */}
          {typers.length > 0 && (
            <div className="mt-1 flex items-center gap-2">
              <div className="flex items-center gap-1 rounded-2xl bg-[#e9ecf2] px-3.5 py-2.5 dark:bg-[#232630]">
                <span className="h-2 w-2 animate-bounce rounded-full bg-slate-400 [animation-delay:-0.2s]" />
                <span className="h-2 w-2 animate-bounce rounded-full bg-slate-400 [animation-delay:-0.1s]" />
                <span className="h-2 w-2 animate-bounce rounded-full bg-slate-400" />
              </div>
            </div>
          )}

          <div ref={bottomRef} />
        </div>
      </div>

      {/* Mobile Long-Press Action Sheet */}
      {actionSheetMsg && (
        <div
          onClick={() => setActionSheetMsgId(null)}
          onContextMenu={(e) => e.preventDefault()}
          className="no-touch-select fixed inset-0 z-50 flex items-end justify-center bg-black/50 p-3 backdrop-blur-xs sm:items-center"
        >
          <div
            onClick={(e) => e.stopPropagation()}
            className="safe-bottom w-full max-w-sm space-y-2.5"
          >
            {/* Quick Reactions Row */}
            <div className="flex items-center justify-around rounded-2xl border border-slate-200 bg-white px-2 py-2 shadow-2xl dark:border-slate-700 dark:bg-[#1b1d24]">
              {QUICK_REACTIONS.map((emoji) => {
                const mine = (actionSheetMsg.reactions ?? []).some(
                  (rx) => rx.emoji === emoji && rx.sender_id === selfId,
                );
                return (
                  <button
                    key={emoji}
                    type="button"
                    onClick={() => {
                      onReact(actionSheetMsg, emoji, mine);
                      setActionSheetMsgId(null);
                    }}
                    className={`flex h-10 w-10 items-center justify-center rounded-full text-2xl transition active:scale-110 ${
                      mine ? 'bg-blue-500/20 dark:bg-blue-500/30' : 'hover:bg-slate-100 dark:hover:bg-slate-800'
                    }`}
                  >
                    {emoji}
                  </button>
                );
              })}
            </div>

            {/* Action Menu Card */}
            <div className="overflow-hidden rounded-2xl border border-slate-200 bg-white shadow-2xl dark:border-slate-700 dark:bg-[#1b1d24]">
              <div className="border-b border-slate-200 px-4 py-2.5 dark:border-slate-800">
                <div className="text-[11px] font-medium text-slate-500 dark:text-slate-400">
                  {actionSheetMsg.is_outgoing
                    ? 'You'
                    : actionSheetMsg.sender_name || actionSheetMsg.sender_id}
                </div>
                <div className="mt-0.5 line-clamp-2 text-xs text-slate-700 dark:text-slate-300">
                  {actionSheetMsg.body ||
                    (actionSheetMsg.attachments?.length ? 'Attachment' : 'Message')}
                </div>
              </div>

              <div className="divide-y divide-slate-100 dark:divide-slate-800/80">
                <button
                  type="button"
                  onClick={() => {
                    onReply(actionSheetMsg);
                    setActionSheetMsgId(null);
                  }}
                  className="flex w-full items-center gap-3 px-4 py-3 text-left text-sm font-medium text-slate-900 active:bg-slate-100 dark:text-white dark:active:bg-slate-800"
                >
                  <Reply className="h-4 w-4 text-slate-500 dark:text-slate-400" />
                  <span>Reply</span>
                </button>

                {actionSheetMsg.is_outgoing && actionSheetMsg.body && (
                  <button
                    type="button"
                    onClick={() => {
                      onEdit(actionSheetMsg);
                      setActionSheetMsgId(null);
                    }}
                    className="flex w-full items-center gap-3 px-4 py-3 text-left text-sm font-medium text-slate-900 active:bg-slate-100 dark:text-white dark:active:bg-slate-800"
                  >
                    <Pencil className="h-4 w-4 text-blue-600 dark:text-blue-400" />
                    <span>Edit message</span>
                  </button>
                )}

                {actionSheetMsg.body && (
                  <button
                    type="button"
                    onClick={() => {
                      void navigator.clipboard?.writeText(actionSheetMsg.body).catch(() => {});
                      setActionSheetMsgId(null);
                    }}
                    className="flex w-full items-center gap-3 px-4 py-3 text-left text-sm font-medium text-slate-900 active:bg-slate-100 dark:text-white dark:active:bg-slate-800"
                  >
                    <Copy className="h-4 w-4 text-slate-500 dark:text-slate-400" />
                    <span>Copy text</span>
                  </button>
                )}

                {actionSheetMsg.is_outgoing && (
                  <button
                    type="button"
                    onClick={() => {
                      const target = actionSheetMsg;
                      setActionSheetMsgId(null);
                      onDelete(target);
                    }}
                    className="flex w-full items-center gap-3 px-4 py-3 text-left text-sm font-medium text-rose-600 active:bg-rose-50 dark:text-rose-400 dark:active:bg-rose-500/10"
                  >
                    <Trash2 className="h-4 w-4" />
                    <span>Delete for everyone</span>
                  </button>
                )}
              </div>
            </div>

            <button
              type="button"
              onClick={() => setActionSheetMsgId(null)}
              className="w-full rounded-2xl border border-slate-200 bg-white py-3 text-center text-sm font-semibold text-slate-700 shadow-xl active:bg-slate-100 dark:border-slate-700 dark:bg-[#1b1d24] dark:text-slate-200 dark:active:bg-slate-800"
            >
              Cancel
            </button>
          </div>
        </div>
      )}

      {/* Media Lightbox */}
      {lightboxAtt && (
        <div
          onClick={() => setLightboxAtt(null)}
          className="fixed inset-0 z-50 flex flex-col items-center justify-center bg-black/90 p-4 backdrop-blur-sm"
        >
          <div className="absolute top-[calc(1rem+env(safe-area-inset-top,0px))] right-4 flex items-center gap-2">
            <a
              href={api.attachmentUrl(lightboxAtt.id, true)}
              download={lightboxAtt.filename}
              onClick={(e) => e.stopPropagation()}
              className="rounded-full bg-slate-800/90 p-2.5 text-white hover:bg-slate-700"
              title="Download"
            >
              <Download className="h-5 w-5" />
            </a>
            <button
              onClick={() => setLightboxAtt(null)}
              className="rounded-full bg-slate-800/90 p-2.5 text-white hover:bg-slate-700"
              title="Close"
            >
              <X className="h-5 w-5" />
            </button>
          </div>

          {lightboxAtt.content_type.startsWith('video/') ? (
            <video
              src={api.attachmentUrl(lightboxAtt.id)}
              controls
              autoPlay
              onClick={(e) => e.stopPropagation()}
              className="max-h-[85vh] max-w-[92vw] rounded-xl"
            />
          ) : (
            <img
              src={api.attachmentUrl(lightboxAtt.id)}
              alt={lightboxAtt.filename}
              onClick={(e) => e.stopPropagation()}
              className="max-h-[85vh] max-w-[92vw] rounded-xl object-contain"
            />
          )}
        </div>
      )}
    </div>
  );
}

function MessageActions({
  isOutgoing,
  onReply,
  onEdit,
  onTogglePicker,
  onDelete,
}: {
  isOutgoing: boolean;
  onReply: () => void;
  onEdit?: () => void;
  onTogglePicker: (e: React.MouseEvent) => void;
  onDelete?: () => void;
}) {
  return (
    <div className="flex shrink-0 items-center gap-0.5 opacity-0 transition-opacity group-hover:opacity-100 focus-within:opacity-100">
      <button
        type="button"
        onClick={onTogglePicker}
        className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-slate-800 dark:text-slate-500 dark:hover:bg-slate-800 dark:hover:text-slate-200"
        title="React"
      >
        <Smile className="h-3.5 w-3.5" />
      </button>
      <button
        type="button"
        onClick={onReply}
        className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-slate-800 dark:text-slate-500 dark:hover:bg-slate-800 dark:hover:text-slate-200"
        title="Reply"
      >
        <Reply className="h-3.5 w-3.5" />
      </button>
      {isOutgoing && onEdit && (
        <button
          type="button"
          onClick={onEdit}
          className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-blue-600 dark:text-slate-500 dark:hover:bg-slate-800 dark:hover:text-blue-400"
          title="Edit message"
        >
          <Pencil className="h-3.5 w-3.5" />
        </button>
      )}
      {isOutgoing && onDelete && (
        <button
          type="button"
          onClick={onDelete}
          className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-rose-600 dark:text-slate-500 dark:hover:bg-slate-800 dark:hover:text-rose-400"
          title="Delete for everyone"
        >
          <Trash2 className="h-3.5 w-3.5" />
        </button>
      )}
    </div>
  );
}

function ReceiptIcon({ status }: { status: Message['delivery_status'] }) {
  switch (status) {
    case 'sending':
      return <Clock className="h-3 w-3 opacity-70" />;
    case 'failed':
      return <AlertCircle className="h-3 w-3 text-rose-300" />;
    case 'sent':
      return <Check className="h-3 w-3 opacity-80" />;
    case 'delivered':
      return <CheckCheck className="h-3 w-3 opacity-80" />;
    case 'read':
    case 'viewed':
      return <CheckCheck className="h-3 w-3 text-cyan-200" />;
    default:
      return null;
  }
}

function AttachmentView({
  attachment,
  isOutgoing,
  onPreview,
}: {
  attachment: Attachment;
  isOutgoing: boolean;
  onPreview: () => void;
}) {
  const url = api.attachmentUrl(attachment.id);
  const ct = attachment.content_type.toLowerCase();

  if (ct.startsWith('image/')) {
    return (
      <button type="button" onClick={onPreview} className="block overflow-hidden rounded-xl">
        <img
          src={url}
          alt={attachment.filename || 'Image'}
          loading="lazy"
          className="max-h-72 w-auto max-w-full rounded-xl object-cover"
        />
      </button>
    );
  }

  if (ct.startsWith('video/')) {
    return (
      <div className="overflow-hidden rounded-xl bg-black/20 dark:bg-black/40">
        <video
          src={url}
          controls
          preload="metadata"
          className="max-h-72 max-w-full rounded-xl"
        />
      </div>
    );
  }

  if (ct.startsWith('audio/') || attachment.voice_note) {
    return (
      <div className="min-w-[220px] rounded-xl bg-black/10 p-2 dark:bg-black/20">
        {attachment.voice_note && (
          <div className="mb-1 text-[10px] font-medium uppercase tracking-wider opacity-75">
            Voice Note
          </div>
        )}
        <audio src={url} controls preload="metadata" className="h-9 w-full" />
      </div>
    );
  }

  return (
    <a
      href={api.attachmentUrl(attachment.id, true)}
      download={attachment.filename}
      className={`flex items-center gap-2.5 rounded-xl px-3 py-2 text-xs transition ${
        isOutgoing
          ? 'bg-black/20 hover:bg-black/30'
          : 'bg-black/5 hover:bg-black/10 dark:bg-black/25 dark:hover:bg-black/40'
      }`}
    >
      <FileText className="h-5 w-5 shrink-0 opacity-80" />
      <div className="min-w-0 flex-1">
        <div className="truncate font-medium">{attachment.filename || 'Download file'}</div>
        <div className="text-[10px] opacity-70">{formatBytes(attachment.size)}</div>
      </div>
      <Download className="h-4 w-4 shrink-0 opacity-80" />
    </a>
  );
}

function formatBytes(bytes: number): string {
  if (!bytes) return '';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function LinkPreviewCard({
  preview,
  isOutgoing,
}: {
  preview: LinkPreview;
  isOutgoing: boolean;
}) {
  const [expanded, setExpanded] = useState(false);
  const [imgFailed, setImgFailed] = useState(false);
  const showImage = Boolean(preview.has_image) && !imgFailed;
  const domain = preview.site_name || formatDomain(preview.url);
  const canExpand = showImage || (preview.description && preview.description.length > 90);

  return (
    <div
      className={`overflow-hidden rounded-xl border text-left transition ${
        isOutgoing
          ? 'border-white/20 bg-black/20 text-white'
          : 'border-slate-300/80 bg-white/85 text-slate-900 dark:border-slate-700/80 dark:bg-[#16181f] dark:text-slate-100'
      }`}
    >
      {expanded && showImage && (
        <a
          href={preview.url}
          target="_blank"
          rel="noopener noreferrer"
          className="block bg-black/20"
        >
          <img
            src={api.previewImageUrl(preview.id)}
            alt={preview.title}
            onError={() => setImgFailed(true)}
            className="max-h-64 w-full object-cover"
          />
        </a>
      )}

      <div className="flex items-start gap-2.5 p-2.5">
        {!expanded && showImage && (
          <button
            type="button"
            onClick={() => setExpanded(true)}
            className="shrink-0 overflow-hidden rounded-lg"
            title="Expand preview"
          >
            <img
              src={api.previewImageUrl(preview.id)}
              alt={preview.title}
              loading="lazy"
              onError={() => setImgFailed(true)}
              className="h-16 w-16 object-cover"
            />
          </button>
        )}

        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5 text-[10px] font-medium uppercase tracking-wide opacity-75">
            <span className="truncate">{domain}</span>
            {preview.oembed_type && (
              <span
                className={`rounded px-1.5 py-0.5 text-[9px] ${
                  isOutgoing
                    ? 'bg-white/15 text-blue-100'
                    : 'bg-slate-200/80 text-slate-700 dark:bg-slate-800 dark:text-slate-300'
                }`}
              >
                {preview.oembed_type}
              </span>
            )}
          </div>

          <a
            href={preview.url}
            target="_blank"
            rel="noopener noreferrer"
            className="mt-0.5 block font-semibold leading-snug hover:underline"
          >
            <span className={expanded ? '' : 'line-clamp-2'}>{preview.title || domain}</span>
          </a>

          {preview.author_name && (
            <div className="mt-0.5 text-[11px] opacity-80">by {preview.author_name}</div>
          )}

          {preview.description && (
            <p
              className={`mt-1 text-xs leading-snug opacity-85 ${
                expanded ? '' : 'line-clamp-2'
              }`}
            >
              {preview.description}
            </p>
          )}

          <div className="mt-1.5 flex items-center justify-between gap-2 text-[11px] opacity-80">
            <a
              href={preview.url}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1 hover:underline"
            >
              <span>Open link</span>
              <ExternalLink className="h-3 w-3" />
            </a>

            {canExpand && (
              <button
                type="button"
                onClick={() => setExpanded((v) => !v)}
                className="inline-flex items-center gap-0.5 font-medium hover:underline"
              >
                {expanded ? (
                  <>
                    <span>Collapse</span>
                    <ChevronUp className="h-3.5 w-3.5" />
                  </>
                ) : (
                  <>
                    <span>Expand</span>
                    <ChevronDown className="h-3.5 w-3.5" />
                  </>
                )}
              </button>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
