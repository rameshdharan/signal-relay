import { useEffect, useMemo, useRef, useState } from 'react';
import {
  Check,
  Mic,
  Paperclip,
  Pencil,
  Send,
  Smile,
  Square,
  X,
  FileText,
  Link2,
  Loader2,
} from 'lucide-react';
import type { Contact, Message, StagedLinkPreview, StagedUpload } from '../types';
import { api } from '../api/client';
import { extractFirstUrl, formatDomain } from '../store/links';
import {
  buildOutboundMentions,
  contactDisplayName,
  filterMentionCandidates,
  findActiveMentionQuery,
  type ActiveMentionQuery,
  type OutboundMention,
  type SelectedMention,
} from '../store/mentions';
import { Avatar } from './Avatar';

const QUICK_EMOJIS = [
  '😀', '😂', '🥰', '😎', '🤔', '😭', '🙏', '🔥',
  '❤️', '👍', '👎', '🎉', '✨', '👀', '💯', '🚀',
];

interface ComposerProps {
  conversationId: string;
  mentionContacts: Contact[];
  replyTo: Message | null;
  editingMessage: Message | null;
  disabled?: boolean;
  onClearReply: () => void;
  onCancelEdit: () => void;
  onSaveEdit: (msg: Message, body: string, mentions?: OutboundMention[]) => Promise<void>;
  onSend: (payload: {
    body: string;
    uploads: StagedUpload[];
    voiceNote?: boolean;
    replyTo: Message | null;
    mentions?: OutboundMention[];
    preview?: StagedLinkPreview | null;
  }) => Promise<void>;
}

export function Composer({
  conversationId,
  mentionContacts,
  replyTo,
  editingMessage,
  disabled,
  onClearReply,
  onCancelEdit,
  onSaveEdit,
  onSend,
}: ComposerProps) {
  const [text, setText] = useState('');
  const [uploads, setUploads] = useState<StagedUpload[]>([]);
  const [uploading, setUploading] = useState(false);
  const [sending, setSending] = useState(false);
  const [showEmoji, setShowEmoji] = useState(false);
  const [error, setError] = useState('');

  // @-mention autocomplete state
  const [activeMention, setActiveMention] = useState<ActiveMentionQuery | null>(null);
  const [mentionIdx, setMentionIdx] = useState(0);
  const [selectedMentions, setSelectedMentions] = useState<SelectedMention[]>([]);

  // Live oEmbed / OpenGraph link preview state
  const [linkPreview, setLinkPreview] = useState<StagedLinkPreview | null>(null);
  const [loadingPreview, setLoadingPreview] = useState(false);
  const dismissedUrlsRef = useRef<Set<string>>(new Set());
  const detectedUrl = useMemo(() => extractFirstUrl(text), [text]);

  // Voice note recording state
  const [recording, setRecording] = useState(false);
  const [recordSeconds, setRecordSeconds] = useState(0);
  const mediaRecorderRef = useRef<MediaRecorder | null>(null);
  const chunksRef = useRef<Blob[]>([]);
  const recordTimerRef = useRef<number | null>(null);

  const fileInputRef = useRef<HTMLInputElement>(null);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const lastTypingSentRef = useRef<number>(0);
  const typingStopTimerRef = useRef<number | null>(null);
  const prevEditingIdRef = useRef<number | null>(null);
  const isEditing = editingMessage !== null;

  const mentionCandidates = useMemo(() => {
    if (!activeMention) return [];
    return filterMentionCandidates(mentionContacts, activeMention.query, 6);
  }, [activeMention, mentionContacts]);

  // Keep highlight index in bounds when candidate list changes
  useEffect(() => {
    setMentionIdx(0);
  }, [activeMention?.query, mentionCandidates.length]);

  // Reset transient state when switching conversations
  useEffect(() => {
    setError('');
    setActiveMention(null);
    setSelectedMentions([]);
    setLinkPreview(null);
    setLoadingPreview(false);
    dismissedUrlsRef.current.clear();
    return () => {
      if (typingStopTimerRef.current) {
        window.clearTimeout(typingStopTimerRef.current);
      }
    };
  }, [conversationId]);

  // Populate or clear composer text when entering/exiting edit mode
  useEffect(() => {
    const nextId = editingMessage?.id ?? null;
    if (nextId === prevEditingIdRef.current) return;
    prevEditingIdRef.current = nextId;

    if (editingMessage) {
      setError('');
      setActiveMention(null);
      setSelectedMentions([]);
      setLinkPreview(null);
      setLoadingPreview(false);
      setText(editingMessage.body);
      requestAnimationFrame(() => {
        const el = textareaRef.current;
        if (el) {
          el.focus();
          el.setSelectionRange(el.value.length, el.value.length);
          resizeTextarea(el);
        }
      });
    } else {
      setText('');
      setError('');
      setActiveMention(null);
      setSelectedMentions([]);
      if (textareaRef.current) {
        textareaRef.current.style.height = 'auto';
        textareaRef.current.style.overflowY = 'hidden';
      }
    }
  }, [editingMessage]);

  // Debounced link preview completion as user types/pastes a URL
  useEffect(() => {
    if (isEditing || !detectedUrl || dismissedUrlsRef.current.has(detectedUrl)) {
      setLinkPreview(null);
      setLoadingPreview(false);
      return;
    }
    if (linkPreview && linkPreview.url === detectedUrl) {
      return;
    }

    let cancelled = false;
    const timer = window.setTimeout(async () => {
      setLoadingPreview(true);
      try {
        const res = await api.fetchLinkPreview(detectedUrl);
        if (!cancelled) {
          setLinkPreview(res);
        }
      } catch {
        if (!cancelled) {
          setLinkPreview(null);
        }
      } finally {
        if (!cancelled) {
          setLoadingPreview(false);
        }
      }
    }, 450);

    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [detectedUrl, linkPreview, isEditing]);

  const emitTyping = (action: 'started' | 'stopped') => {
    void api.sendTyping(conversationId, action).catch(() => {});
  };

  const syncMentionQuery = (val: string, caret: number | null) => {
    if (caret === null) {
      setActiveMention(null);
      return;
    }
    const labels = selectedMentions.map((m) => m.label);
    setActiveMention(findActiveMentionQuery(val, caret, labels));
  };

  const resizeTextarea = (el: HTMLTextAreaElement | null) => {
    if (!el) return;
    el.style.height = 'auto';
    // scrollHeight excludes top+bottom borders (2px); include them so a 1-line textarea never overflows by 2px
    const contentHeight = el.scrollHeight + 2;
    const maxHeight = 160;
    el.style.height = `${Math.min(contentHeight, maxHeight)}px`;
    el.style.overflowY = contentHeight > maxHeight ? 'auto' : 'hidden';
  };

  const handleTextChange = (val: string, caret?: number | null) => {
    setText(val);
    const el = textareaRef.current;
    resizeTextarea(el);

    syncMentionQuery(val, caret !== undefined ? caret : el?.selectionStart ?? val.length);

    const now = Date.now();
    if (val.trim().length > 0) {
      if (now - lastTypingSentRef.current > 4000) {
        lastTypingSentRef.current = now;
        emitTyping('started');
      }
      if (typingStopTimerRef.current) {
        window.clearTimeout(typingStopTimerRef.current);
      }
      typingStopTimerRef.current = window.setTimeout(() => {
        emitTyping('stopped');
        lastTypingSentRef.current = 0;
      }, 5000);
    }
  };

  const selectMention = (contact: Contact) => {
    if (!activeMention) return;
    const displayName = contactDisplayName(contact);
    const label = `@${displayName}`;
    const insertion = `${label} `;

    const before = text.slice(0, activeMention.start);
    const after = text.slice(activeMention.end);
    const nextText = before + insertion + after;
    const nextCaret = before.length + insertion.length;

    const recipient = contact.phone_number || contact.uuid || contact.id;
    setSelectedMentions((prev) => [...prev, { contactId: contact.id, recipient, label }]);
    setActiveMention(null);
    setText(nextText);

    requestAnimationFrame(() => {
      const el = textareaRef.current;
      if (el) {
        el.focus();
        el.setSelectionRange(nextCaret, nextCaret);
        resizeTextarea(el);
      }
    });
  };

  const handleFiles = async (fileList: FileList | File[]) => {
    const files = Array.from(fileList);
    if (files.length === 0) return;
    setError('');
    setUploading(true);
    try {
      const staged = await api.uploadAttachments(files);
      setUploads((prev) => [...prev, ...staged]);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Upload failed');
    } finally {
      setUploading(false);
    }
  };

  const handlePaste = (e: React.ClipboardEvent) => {
    const files: File[] = [];
    for (const item of Array.from(e.clipboardData.items)) {
      if (item.kind === 'file') {
        const f = item.getAsFile();
        if (f) files.push(f);
      }
    }
    if (files.length > 0) {
      e.preventDefault();
      void handleFiles(files);
    }
  };

  const handleDrop = (e: React.DragEvent) => {
    e.preventDefault();
    if (e.dataTransfer.files?.length > 0) {
      void handleFiles(e.dataTransfer.files);
    }
  };

  const submitSend = async () => {
    const trimmed = text.trim();
    if (editingMessage) {
      if (!trimmed || sending || disabled) return;
      if (trimmed === editingMessage.body.trim()) {
        onCancelEdit();
        return;
      }
      setSending(true);
      setError('');
      setActiveMention(null);
      const outboundMentions = buildOutboundMentions(trimmed, selectedMentions);
      try {
        await onSaveEdit(
          editingMessage,
          trimmed,
          outboundMentions.length > 0 ? outboundMentions : undefined,
        );
      } catch (err) {
        setError(err instanceof Error ? err.message : 'Failed to edit message');
      } finally {
        setSending(false);
      }
      return;
    }

    if ((!trimmed && uploads.length === 0) || sending || uploading || disabled) return;

    setSending(true);
    setError('');
    setActiveMention(null);
    if (typingStopTimerRef.current) {
      window.clearTimeout(typingStopTimerRef.current);
      typingStopTimerRef.current = null;
    }
    lastTypingSentRef.current = 0;

    const currentUploads = uploads;
    const currentReply = replyTo;
    const currentMentions = selectedMentions;
    const currentPreview = linkPreview;
    const outboundMentions = buildOutboundMentions(trimmed, currentMentions);

    setText('');
    setUploads([]);
    setSelectedMentions([]);
    setLinkPreview(null);
    dismissedUrlsRef.current.clear();
    onClearReply();
    if (textareaRef.current) {
      textareaRef.current.style.height = 'auto';
      textareaRef.current.style.overflowY = 'hidden';
    }

    try {
      await onSend({
        body: trimmed,
        uploads: currentUploads,
        replyTo: currentReply,
        mentions: outboundMentions.length > 0 ? outboundMentions : undefined,
        preview: currentPreview,
      });
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to send message');
      setText(trimmed);
      setUploads(currentUploads);
      setSelectedMentions(currentMentions);
      setLinkPreview(currentPreview);
    } finally {
      setSending(false);
    }
  };

  const startVoiceRecording = async () => {
    if (recording) return;
    setError('');
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const preferredMime = MediaRecorder.isTypeSupported('audio/mp4')
        ? 'audio/mp4'
        : MediaRecorder.isTypeSupported('audio/webm;codecs=opus')
          ? 'audio/webm;codecs=opus'
          : 'audio/webm';

      const recorder = new MediaRecorder(stream, { mimeType: preferredMime });
      chunksRef.current = [];
      recorder.ondataavailable = (ev) => {
        if (ev.data.size > 0) chunksRef.current.push(ev.data);
      };
      recorder.onstop = async () => {
        stream.getTracks().forEach((t) => t.stop());
        if (recordTimerRef.current) {
          window.clearInterval(recordTimerRef.current);
          recordTimerRef.current = null;
        }
        const blob = new Blob(chunksRef.current, { type: preferredMime });
        if (blob.size < 256) return;

        const ext = preferredMime.includes('mp4') ? 'm4a' : 'webm';
        const file = new File([blob], `voice-note-${Date.now()}.${ext}`, {
          type: preferredMime.split(';')[0],
        });
        setUploading(true);
        try {
          const staged = await api.uploadAttachments([file]);
          await onSend({ body: '', uploads: staged, voiceNote: true, replyTo });
          onClearReply();
        } catch (err) {
          setError(err instanceof Error ? err.message : 'Failed to send voice note');
        } finally {
          setUploading(false);
        }
      };

      mediaRecorderRef.current = recorder;
      recorder.start();
      setRecording(true);
      setRecordSeconds(0);
      recordTimerRef.current = window.setInterval(() => {
        setRecordSeconds((s) => s + 1);
      }, 1000);
    } catch {
      setError('Microphone permission denied or requires HTTPS.');
    }
  };

  const stopVoiceRecording = (cancel = false) => {
    const rec = mediaRecorderRef.current;
    if (!rec) return;
    if (cancel) {
      chunksRef.current = [];
    }
    rec.stop();
    mediaRecorderRef.current = null;
    setRecording(false);
  };

  const showMentionPopup = activeMention !== null && mentionCandidates.length > 0 && !recording;

  return (
    <div
      onDragOver={(e) => e.preventDefault()}
      onDrop={handleDrop}
      className="safe-bottom border-t border-slate-200 bg-[#f6f7f9] px-3 pt-2.5 dark:border-slate-800/80 dark:bg-[#16181f]"
    >
      <div className="mx-auto max-w-3xl">
        {/* Editing Banner */}
        {editingMessage && (
          <div className="mb-2 flex items-center justify-between gap-2 rounded-xl border-l-2 border-amber-500 bg-white px-3 py-2 text-xs shadow-2xs dark:bg-[#1b1d24]">
            <div className="min-w-0 flex-1">
              <div className="flex items-center gap-1.5 font-medium text-amber-600 dark:text-amber-400">
                <Pencil className="h-3 w-3" />
                <span>Editing message</span>
              </div>
              <div className="truncate text-slate-500 dark:text-slate-400">
                {editingMessage.body}
              </div>
            </div>
            <button
              type="button"
              onClick={onCancelEdit}
              title="Cancel editing (Esc)"
              className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-slate-900 dark:hover:bg-slate-800 dark:hover:text-white"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
        )}

        {/* Reply Banner */}
        {!editingMessage && replyTo && (
          <div className="mb-2 flex items-center justify-between gap-2 rounded-xl border-l-2 border-blue-500 bg-white px-3 py-2 text-xs shadow-2xs dark:bg-[#1b1d24]">
            <div className="min-w-0 flex-1">
              <div className="font-medium text-blue-600 dark:text-blue-400">
                Replying to {replyTo.is_outgoing ? 'yourself' : replyTo.sender_name || replyTo.sender_id}
              </div>
              <div className="truncate text-slate-500 dark:text-slate-400">
                {replyTo.body || (replyTo.attachments?.length ? 'Attachment' : '')}
              </div>
            </div>
            <button
              type="button"
              onClick={onClearReply}
              className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-slate-900 dark:hover:bg-slate-800 dark:hover:text-white"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
        )}

        {/* Live Link Preview Completion Card */}
        {loadingPreview && !linkPreview && (
          <div className="mb-2 flex items-center gap-2 rounded-xl border border-slate-200 bg-white px-3 py-2 text-xs text-slate-500 dark:border-slate-800 dark:bg-[#1b1d24] dark:text-slate-400">
            <Loader2 className="h-3.5 w-3.5 animate-spin text-blue-500" />
            Fetching link preview...
          </div>
        )}
        {linkPreview && (
          <div className="mb-2 flex items-center gap-3 rounded-xl border border-slate-200 bg-white p-2.5 text-xs shadow-2xs dark:border-slate-700/80 dark:bg-[#1b1d24]">
            {linkPreview.has_image ? (
              <img
                src={api.stagedPreviewImageUrl(linkPreview.id)}
                alt={linkPreview.title}
                className="h-14 w-14 shrink-0 rounded-lg object-cover"
              />
            ) : (
              <div className="flex h-11 w-11 shrink-0 items-center justify-center rounded-lg bg-blue-50 text-blue-600 dark:bg-blue-500/15 dark:text-blue-400">
                <Link2 className="h-5 w-5" />
              </div>
            )}
            <div className="min-w-0 flex-1">
              <div className="flex items-center gap-1.5 text-[10px] font-medium uppercase tracking-wide text-slate-400">
                <span className="truncate">{linkPreview.site_name || formatDomain(linkPreview.url)}</span>
                {linkPreview.oembed_type && (
                  <span className="rounded bg-slate-100 px-1.5 py-0.5 text-[9px] text-slate-600 dark:bg-slate-800 dark:text-slate-300">
                    {linkPreview.oembed_type}
                  </span>
                )}
              </div>
              <div className="truncate font-semibold text-slate-900 dark:text-white">
                {linkPreview.title}
              </div>
              {(linkPreview.author_name || linkPreview.description) && (
                <div className="truncate text-slate-500 dark:text-slate-400">
                  {linkPreview.author_name ? `${linkPreview.author_name} · ` : ''}
                  {linkPreview.description}
                </div>
              )}
            </div>
            <button
              type="button"
              onClick={() => {
                dismissedUrlsRef.current.add(linkPreview.url);
                setLinkPreview(null);
              }}
              title="Remove link preview"
              className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-slate-900 dark:hover:bg-slate-800 dark:hover:text-white"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
        )}

        {/* Staged Attachments Preview Strip */}
        {uploads.length > 0 && (
          <div className="mb-2 flex flex-wrap gap-2">
            {uploads.map((up) => (
              <div
                key={up.id}
                className="flex items-center gap-2 rounded-xl border border-slate-200 bg-white px-2.5 py-1.5 text-xs text-slate-700 dark:border-slate-700 dark:bg-[#1b1d24] dark:text-slate-200"
              >
                <FileText className="h-3.5 w-3.5 text-blue-600 dark:text-blue-400" />
                <span className="max-w-[160px] truncate">{up.filename}</span>
                <button
                  type="button"
                  onClick={() => setUploads((prev) => prev.filter((x) => x.id !== up.id))}
                  className="rounded text-slate-400 hover:text-slate-900 dark:hover:text-white"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              </div>
            ))}
          </div>
        )}

        {error && <div className="mb-2 text-xs text-rose-600 dark:text-rose-400">{error}</div>}

        {/* Input Row */}
        <div className="relative flex items-end gap-2">
          {/* @-Mention Autocomplete Popup */}
          {showMentionPopup && (
            <div
              role="listbox"
              aria-label="Mention a contact"
              className="absolute right-0 bottom-13 left-0 z-30 max-h-64 overflow-y-auto rounded-2xl border border-slate-200 bg-white p-1.5 shadow-2xl sm:right-auto sm:left-22 sm:w-80 dark:border-slate-700 dark:bg-[#1b1d24]"
            >
              {mentionCandidates.map((ct, i) => {
                const name = contactDisplayName(ct);
                const subtitle =
                  ct.phone_number && ct.phone_number !== name
                    ? ct.phone_number
                    : ct.username && ct.username !== name
                      ? `@${ct.username}`
                      : '';
                const highlighted = i === mentionIdx;
                return (
                  <button
                    key={ct.id}
                    type="button"
                    role="option"
                    aria-selected={highlighted}
                    onMouseEnter={() => setMentionIdx(i)}
                    onMouseDown={(e) => {
                      e.preventDefault();
                      selectMention(ct);
                    }}
                    className={`flex w-full items-center gap-2.5 rounded-xl px-2.5 py-2 text-left transition ${
                      highlighted
                        ? 'bg-blue-50 text-slate-900 dark:bg-blue-600/25 dark:text-white'
                        : 'text-slate-800 hover:bg-slate-100 dark:text-slate-200 dark:hover:bg-slate-800/70'
                    }`}
                  >
                    <Avatar
                      id={ct.id}
                      name={name}
                      avatarUrl={ct.has_avatar ? api.contactAvatarUrl(ct.id) : undefined}
                      size="sm"
                    />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-sm font-medium">{name}</div>
                      {subtitle && (
                        <div className="truncate text-[11px] text-slate-500 dark:text-slate-400">
                          {subtitle}
                        </div>
                      )}
                    </div>
                  </button>
                );
              })}
            </div>
          )}

          {showEmoji && (
            <div className="absolute bottom-14 left-0 z-30 grid grid-cols-8 gap-1 rounded-2xl border border-slate-200 bg-white p-2.5 shadow-2xl dark:border-slate-700 dark:bg-[#1b1d24]">
              {QUICK_EMOJIS.map((em) => (
                <button
                  key={em}
                  type="button"
                  onClick={() => {
                    handleTextChange(text + em);
                    setShowEmoji(false);
                    textareaRef.current?.focus();
                  }}
                  className="rounded-lg p-1.5 text-lg hover:bg-slate-100 dark:hover:bg-slate-800"
                >
                  {em}
                </button>
              ))}
            </div>
          )}

          <input
            ref={fileInputRef}
            type="file"
            multiple
            className="hidden"
            onChange={(e) => {
              if (e.target.files) void handleFiles(e.target.files);
              e.target.value = '';
            }}
          />

          {!isEditing && (
            <button
              type="button"
              disabled={uploading || recording}
              onClick={() => fileInputRef.current?.click()}
              className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl text-slate-500 transition hover:bg-slate-200/70 hover:text-slate-900 disabled:opacity-40 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
              title="Attach files"
            >
              <Paperclip className="h-5 w-5" />
            </button>
          )}

          <button
            type="button"
            disabled={recording}
            onClick={() => setShowEmoji((v) => !v)}
            className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl text-slate-500 transition hover:bg-slate-200/70 hover:text-slate-900 disabled:opacity-40 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
            title="Emoji"
          >
            <Smile className="h-5 w-5" />
          </button>

          {recording ? (
            <div className="flex h-10 flex-1 items-center justify-between rounded-xl border border-rose-300 bg-rose-50 px-3.5 text-sm text-rose-700 dark:border-rose-500/40 dark:bg-rose-500/10 dark:text-rose-200">
              <span className="flex items-center gap-2">
                <span className="h-2.5 w-2.5 animate-pulse rounded-full bg-rose-500" />
                Recording voice note ({Math.floor(recordSeconds / 60)}:
                {String(recordSeconds % 60).padStart(2, '0')})
              </span>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => stopVoiceRecording(true)}
                  className="rounded-lg px-2 py-1 text-xs text-slate-600 hover:bg-slate-200 dark:text-slate-300 dark:hover:bg-slate-800"
                >
                  Cancel
                </button>
                <button
                  type="button"
                  onClick={() => stopVoiceRecording(false)}
                  className="inline-flex items-center gap-1 rounded-lg bg-rose-600 px-2.5 py-1 text-xs font-medium text-white hover:bg-rose-500"
                >
                  <Square className="h-3 w-3 fill-current" />
                  Send
                </button>
              </div>
            </div>
          ) : (
            <textarea
              ref={textareaRef}
              rows={1}
              value={text}
              onChange={(e) => handleTextChange(e.target.value, e.target.selectionStart)}
              onClick={(e) =>
                syncMentionQuery(e.currentTarget.value, e.currentTarget.selectionStart)
              }
              onKeyUp={(e) => {
                if (['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(e.key)) {
                  syncMentionQuery(e.currentTarget.value, e.currentTarget.selectionStart);
                }
              }}
              onPaste={handlePaste}
              onKeyDown={(e) => {
                if (showMentionPopup) {
                  if (e.key === 'ArrowDown') {
                    e.preventDefault();
                    setMentionIdx((i) => (i + 1) % mentionCandidates.length);
                    return;
                  }
                  if (e.key === 'ArrowUp') {
                    e.preventDefault();
                    setMentionIdx(
                      (i) => (i - 1 + mentionCandidates.length) % mentionCandidates.length,
                    );
                    return;
                  }
                  if (e.key === 'Enter' || e.key === 'Tab') {
                    e.preventDefault();
                    const picked = mentionCandidates[mentionIdx];
                    if (picked) selectMention(picked);
                    return;
                  }
                  if (e.key === 'Escape') {
                    e.preventDefault();
                    setActiveMention(null);
                    return;
                  }
                }
                if (e.key === 'Escape' && editingMessage) {
                  e.preventDefault();
                  onCancelEdit();
                  return;
                }
                if (e.key === 'Enter' && !e.shiftKey) {
                  e.preventDefault();
                  void submitSend();
                }
              }}
              placeholder={
                isEditing
                  ? 'Edit message...'
                  : uploading
                    ? 'Uploading attachment...'
                    : 'Signal message'
              }
              className="max-h-40 min-h-[42px] flex-1 resize-none overflow-y-hidden rounded-xl border border-slate-300 bg-white px-3.5 py-2.5 text-sm leading-5 text-slate-900 placeholder-slate-400 outline-none focus:border-blue-500 dark:border-slate-700/80 dark:bg-[#121318] dark:text-white dark:placeholder-slate-500"
            />
          )}

          {isEditing ? (
            <button
              type="button"
              disabled={!text.trim() || sending || disabled}
              onClick={() => void submitSend()}
              className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl bg-[#2c6bed] text-white transition hover:bg-blue-600 disabled:opacity-40"
              title="Save edit"
            >
              {sending ? <Loader2 className="h-4 w-4 animate-spin" /> : <Check className="h-4 w-4" />}
            </button>
          ) : !recording && (text.trim() || uploads.length > 0) ? (
            <button
              type="button"
              disabled={sending || uploading || disabled}
              onClick={() => void submitSend()}
              className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl bg-[#2c6bed] text-white transition hover:bg-blue-600 disabled:opacity-40"
              title="Send message"
            >
              <Send className="h-4 w-4" />
            </button>
          ) : !recording ? (
            <button
              type="button"
              disabled={uploading || disabled}
              onClick={() => void startVoiceRecording()}
              className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl text-slate-500 transition hover:bg-slate-200/70 hover:text-slate-900 disabled:opacity-40 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
              title="Record voice note"
            >
              <Mic className="h-5 w-5" />
            </button>
          ) : null}
        </div>
      </div>
    </div>
  );
}
