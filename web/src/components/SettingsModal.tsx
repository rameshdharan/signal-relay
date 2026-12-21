import { useEffect, useState } from 'react';
import {
  Bell,
  BellOff,
  EyeOff,
  LogOut,
  RefreshCw,
  Shield,
  Smartphone,
  Trash2,
  X,
} from 'lucide-react';
import { api } from '../api/client';
import type { Session } from '../types';

interface SettingsModalProps {
  account: string;
  onClose: () => void;
  onSync: () => Promise<void>;
  onLogout: () => void;
}

function urlBase64ToUint8Array(base64String: string): Uint8Array<ArrayBuffer> {
  const padding = '='.repeat((4 - (base64String.length % 4)) % 4);
  const base64 = (base64String + padding).replace(/-/g, '+').replace(/_/g, '/');
  const raw = window.atob(base64);
  const buf = new ArrayBuffer(raw.length);
  const out = new Uint8Array(buf);
  for (let i = 0; i < raw.length; i++) {
    out[i] = raw.charCodeAt(i);
  }
  return out;
}

export function SettingsModal({ account, onClose, onSync, onLogout }: SettingsModalProps) {
  const [sessions, setSessions] = useState<Session[]>([]);
  const [currentSessionId, setCurrentSessionId] = useState('');
  const [pushSupported, setPushSupported] = useState(false);
  const [pushEnabled, setPushEnabled] = useState(false);
  const [hidePreview, setHidePreview] = useState(false);
  const [pushBusy, setPushBusy] = useState(false);
  const [pushMsg, setPushMsg] = useState('');
  const [syncing, setSyncing] = useState(false);

  const isIOS = /iPad|iPhone|iPod/.test(navigator.userAgent);
  const isStandalone =
    window.matchMedia('(display-mode: standalone)').matches ||
    Boolean((navigator as any).standalone);

  useEffect(() => {
    void api.listSessions().then((res) => {
      setSessions(res.sessions);
      setCurrentSessionId(res.current_session_id);
    });

    const supported = 'serviceWorker' in navigator && 'PushManager' in window;
    setPushSupported(supported);
    if (supported) {
      navigator.serviceWorker.ready
        .then((reg) => reg.pushManager.getSubscription())
        .then((sub) => setPushEnabled(Boolean(sub)))
        .catch(() => {});
    }
  }, []);

  const togglePush = async (enable: boolean, hide = hidePreview) => {
    setPushMsg('');
    setPushBusy(true);
    try {
      const reg = await navigator.serviceWorker.ready;
      if (enable) {
        const perm = await Notification.requestPermission();
        if (perm !== 'granted') {
          setPushMsg('Notification permission was denied by your browser.');
          return;
        }
        const { public_key } = await api.getVapidKey();
        let sub = await reg.pushManager.getSubscription();
        if (!sub) {
          sub = await reg.pushManager.subscribe({
            userVisibleOnly: true,
            applicationServerKey: urlBase64ToUint8Array(public_key),
          });
        }
        await api.subscribePush(sub.toJSON(), hide);
        setPushEnabled(true);
        setPushMsg('Push notifications enabled for this device.');
      } else {
        const sub = await reg.pushManager.getSubscription();
        if (sub) {
          await api.unsubscribePush(sub.endpoint);
          await sub.unsubscribe();
        }
        setPushEnabled(false);
        setPushMsg('Push notifications disabled.');
      }
    } catch (err) {
      setPushMsg(err instanceof Error ? err.message : 'Push configuration failed.');
    } finally {
      setPushBusy(false);
    }
  };

  const handleToggleHidePreview = async () => {
    const next = !hidePreview;
    setHidePreview(next);
    if (pushEnabled) {
      await togglePush(true, next);
    }
  };

  const handleRevokeSession = async (id: string) => {
    await api.deleteSession(id);
    setSessions((prev) => prev.filter((s) => s.id !== id));
  };

  const handleSync = async () => {
    setSyncing(true);
    try {
      await onSync();
    } finally {
      setSyncing(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4 backdrop-blur-xs">
      <div className="flex max-h-[85vh] w-full max-w-lg flex-col rounded-2xl border border-slate-800 bg-[#1b1d24] shadow-2xl">
        <div className="flex items-center justify-between border-b border-slate-800 px-5 py-4">
          <h2 className="text-base font-semibold text-white">Settings</h2>
          <button
            onClick={onClose}
            className="rounded-lg p-1 text-slate-400 hover:bg-slate-800 hover:text-white"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="flex-1 space-y-6 overflow-y-auto p-5">
          {/* Linked Account */}
          <section className="rounded-xl border border-slate-800 bg-[#121318] p-4">
            <div className="flex items-center justify-between">
              <div className="flex items-center gap-3">
                <Smartphone className="h-5 w-5 text-blue-400" />
                <div>
                  <div className="text-xs text-slate-400">Linked Signal Account</div>
                  <div className="text-sm font-medium text-white">
                    {account || 'Not linked'}
                  </div>
                </div>
              </div>
              <button
                onClick={handleSync}
                disabled={syncing}
                className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-800 disabled:opacity-50"
              >
                <RefreshCw className={`h-3.5 w-3.5 ${syncing ? 'animate-spin' : ''}`} />
                Resync
              </button>
            </div>
          </section>

          {/* Web Push Notifications */}
          <section className="space-y-3 rounded-xl border border-slate-800 bg-[#121318] p-4">
            <div className="flex items-center justify-between">
              <div className="flex items-center gap-2.5">
                {pushEnabled ? (
                  <Bell className="h-5 w-5 text-emerald-400" />
                ) : (
                  <BellOff className="h-5 w-5 text-slate-400" />
                )}
                <div>
                  <div className="text-sm font-medium text-white">Web Push Notifications</div>
                  <div className="text-xs text-slate-400">
                    End-to-end encrypted VAPID background alerts
                  </div>
                </div>
              </div>
              {pushSupported && (
                <button
                  disabled={pushBusy}
                  onClick={() => void togglePush(!pushEnabled)}
                  className={`rounded-lg px-3 py-1.5 text-xs font-medium transition ${
                    pushEnabled
                      ? 'bg-slate-800 text-slate-200 hover:bg-slate-700'
                      : 'bg-[#2c6bed] text-white hover:bg-blue-600'
                  }`}
                >
                  {pushEnabled ? 'Disable' : 'Enable'}
                </button>
              )}
            </div>

            {!pushSupported && (
              <p className="rounded-lg bg-amber-500/10 p-2.5 text-xs text-amber-200">
                {isIOS && !isStandalone
                  ? 'On iOS, tap Share → "Add to Home Screen" and open SignalRelay from your Home Screen to enable Web Push notifications.'
                  : 'Web Push requires HTTPS and a supported browser Service Worker.'}
              </p>
            )}

            {pushSupported && (
              <label className="flex cursor-pointer items-center justify-between border-t border-slate-800 pt-3 text-xs text-slate-300">
                <span className="flex items-center gap-2">
                  <EyeOff className="h-4 w-4 text-slate-400" />
                  Hide message preview in notifications
                </span>
                <input
                  type="checkbox"
                  checked={hidePreview}
                  onChange={() => void handleToggleHidePreview()}
                  className="h-4 w-4 rounded accent-blue-600"
                />
              </label>
            )}

            {pushMsg && <p className="text-xs text-blue-300">{pushMsg}</p>}
          </section>

          {/* Active Sessions */}
          <section className="space-y-2.5">
            <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-slate-400">
              <Shield className="h-3.5 w-3.5" />
              Active Devices ({sessions.length})
            </div>
            <div className="space-y-2">
              {sessions.map((s) => {
                const isCurrent = s.id === currentSessionId;
                return (
                  <div
                    key={s.id}
                    className="flex items-center justify-between rounded-xl border border-slate-800 bg-[#121318] px-3.5 py-2.5"
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2 text-sm font-medium text-slate-100">
                        <span className="truncate">{s.label || 'Web Session'}</span>
                        {isCurrent && (
                          <span className="rounded-full bg-blue-500/20 px-2 py-0.5 text-[10px] text-blue-300">
                            This device
                          </span>
                        )}
                      </div>
                      <div className="text-[11px] text-slate-500">
                        Last active {new Date(s.last_used_at).toLocaleString()}
                      </div>
                    </div>
                    {!isCurrent && (
                      <button
                        onClick={() => void handleRevokeSession(s.id)}
                        className="rounded-lg p-1.5 text-slate-400 hover:bg-slate-800 hover:text-rose-400"
                        title="Revoke session"
                      >
                        <Trash2 className="h-4 w-4" />
                      </button>
                    )}
                  </div>
                );
              })}
            </div>
          </section>
        </div>

        <div className="flex items-center justify-end border-t border-slate-800 px-5 py-3.5">
          <button
            onClick={onLogout}
            className="inline-flex items-center gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-2 text-xs font-medium text-rose-300 hover:bg-rose-500/20"
          >
            <LogOut className="h-4 w-4" />
            Sign Out
          </button>
        </div>
      </div>
    </div>
  );
}
