import { useEffect, useState } from 'react';
import {
  Bell,
  BellOff,
  EyeOff,
  LogOut,
  Monitor,
  Moon,
  RefreshCw,
  Shield,
  Smartphone,
  Sun,
  Trash2,
  X,
} from 'lucide-react';
import { api } from '../api/client';
import type { Session } from '../types';
import type { ThemeMode } from '../store/theme';

interface SettingsModalProps {
  account: string;
  themeMode: ThemeMode;
  onChangeTheme: (mode: ThemeMode) => void;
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

export function SettingsModal({
  account,
  themeMode,
  onChangeTheme,
  onClose,
  onSync,
  onLogout,
}: SettingsModalProps) {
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
        .then((sub) => {
          setPushEnabled(Boolean(sub));
          // Re-sync existing browser subscription with server in case session was renewed
          if (sub) {
            void api.subscribePush(sub.toJSON(), hidePreview).catch(() => {});
          }
        })
        .catch(() => {});
    }
  }, []);

  const sendTestPush = async () => {
    setPushMsg('');
    setPushBusy(true);
    try {
      const reg = await navigator.serviceWorker.ready;
      const sub = await reg.pushManager.getSubscription();
      if (sub) {
        await api.subscribePush(sub.toJSON(), hidePreview);
      }
      const res = await api.testPush();
      if (res.sent > 0 && res.failed === 0) {
        setPushMsg('Test notification sent! You should see an OS alert shortly.');
      } else {
        setPushMsg(
          `Push failed (${res.failed} failed): ${res.errors?.join('; ') || 'unknown error'}`,
        );
      }
    } catch (err) {
      setPushMsg(err instanceof Error ? err.message : 'Test push failed.');
    } finally {
      setPushBusy(false);
    }
  };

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

  const themeOptions: { value: ThemeMode; label: string; icon: typeof Monitor }[] = [
    { value: 'system', label: 'System', icon: Monitor },
    { value: 'light', label: 'Light', icon: Sun },
    { value: 'dark', label: 'Dark', icon: Moon },
  ];

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 px-4 pt-[calc(1rem+env(safe-area-inset-top,0px))] pb-[calc(1rem+env(safe-area-inset-bottom,0px))] backdrop-blur-xs dark:bg-black/70">
      <div className="flex max-h-full w-full max-w-lg flex-col rounded-2xl border border-slate-200 bg-white shadow-2xl dark:border-slate-800 dark:bg-[#1b1d24]">
        <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4 dark:border-slate-800">
          <h2 className="text-base font-semibold text-slate-900 dark:text-white">Settings</h2>
          <button
            onClick={onClose}
            className="rounded-lg p-1 text-slate-500 hover:bg-slate-100 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="flex-1 space-y-6 overflow-y-auto p-5">
          {/* Appearance */}
          <section className="rounded-xl border border-slate-200 bg-[#f6f7f9] p-4 dark:border-slate-800 dark:bg-[#121318]">
            <div className="mb-3">
              <div className="text-sm font-medium text-slate-900 dark:text-white">Appearance</div>
              <div className="text-xs text-slate-500 dark:text-slate-400">
                Choose light, dark, or match your OS theme
              </div>
            </div>
            <div className="grid grid-cols-3 gap-1.5 rounded-xl bg-slate-200/70 p-1 dark:bg-[#1b1d24]">
              {themeOptions.map(({ value, label, icon: Icon }) => {
                const active = themeMode === value;
                return (
                  <button
                    key={value}
                    type="button"
                    onClick={() => onChangeTheme(value)}
                    className={`flex items-center justify-center gap-1.5 rounded-lg py-2 text-xs font-medium transition ${
                      active
                        ? 'bg-white text-slate-900 shadow-xs dark:bg-[#2c6bed] dark:text-white'
                        : 'text-slate-600 hover:text-slate-900 dark:text-slate-400 dark:hover:text-white'
                    }`}
                  >
                    <Icon className="h-3.5 w-3.5" />
                    {label}
                  </button>
                );
              })}
            </div>
          </section>

          {/* Linked Account */}
          <section className="rounded-xl border border-slate-200 bg-[#f6f7f9] p-4 dark:border-slate-800 dark:bg-[#121318]">
            <div className="flex items-center justify-between">
              <div className="flex items-center gap-3">
                <Smartphone className="h-5 w-5 text-blue-600 dark:text-blue-400" />
                <div>
                  <div className="text-xs text-slate-500 dark:text-slate-400">
                    Linked Signal Account
                  </div>
                  <div className="text-sm font-medium text-slate-900 dark:text-white">
                    {account || 'Not linked'}
                  </div>
                </div>
              </div>
              <button
                onClick={handleSync}
                disabled={syncing}
                className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50 disabled:opacity-50 dark:border-slate-700 dark:bg-transparent dark:text-slate-200 dark:hover:bg-slate-800"
              >
                <RefreshCw className={`h-3.5 w-3.5 ${syncing ? 'animate-spin' : ''}`} />
                Resync
              </button>
            </div>
          </section>

          {/* Web Push Notifications */}
          <section className="space-y-3 rounded-xl border border-slate-200 bg-[#f6f7f9] p-4 dark:border-slate-800 dark:bg-[#121318]">
            <div className="flex items-center justify-between">
              <div className="flex items-center gap-2.5">
                {pushEnabled ? (
                  <Bell className="h-5 w-5 text-emerald-600 dark:text-emerald-400" />
                ) : (
                  <BellOff className="h-5 w-5 text-slate-400" />
                )}
                <div>
                  <div className="text-sm font-medium text-slate-900 dark:text-white">
                    Web Push Notifications
                  </div>
                  <div className="text-xs text-slate-500 dark:text-slate-400">
                    End-to-end encrypted VAPID background alerts
                  </div>
                </div>
              </div>
              {pushSupported && (
                <div className="flex items-center gap-2">
                  {pushEnabled && (
                    <button
                      disabled={pushBusy}
                      onClick={() => void sendTestPush()}
                      className="rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-xs font-medium text-slate-700 transition hover:bg-slate-50 disabled:opacity-50 dark:border-slate-700 dark:bg-transparent dark:text-slate-200 dark:hover:bg-slate-800"
                    >
                      Test
                    </button>
                  )}
                  <button
                    disabled={pushBusy}
                    onClick={() => void togglePush(!pushEnabled)}
                    className={`rounded-lg px-3 py-1.5 text-xs font-medium transition ${
                      pushEnabled
                        ? 'bg-slate-200 text-slate-800 hover:bg-slate-300 dark:bg-slate-800 dark:text-slate-200 dark:hover:bg-slate-700'
                        : 'bg-[#2c6bed] text-white hover:bg-blue-600'
                    }`}
                  >
                    {pushEnabled ? 'Disable' : 'Enable'}
                  </button>
                </div>
              )}
            </div>

            {!pushSupported && (
              <p className="rounded-lg bg-amber-100 p-2.5 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200">
                {isIOS && !isStandalone
                  ? 'On iOS, tap Share → "Add to Home Screen" and open SignalRelay from your Home Screen to enable Web Push notifications.'
                  : 'Web Push requires HTTPS and a supported browser Service Worker.'}
              </p>
            )}

            {pushSupported && (
              <label className="flex cursor-pointer items-center justify-between border-t border-slate-200 pt-3 text-xs text-slate-700 dark:border-slate-800 dark:text-slate-300">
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

            {pushMsg && <p className="text-xs text-blue-600 dark:text-blue-300">{pushMsg}</p>}
          </section>

          {/* Active Sessions */}
          <section className="space-y-2.5">
            <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-slate-500 dark:text-slate-400">
              <Shield className="h-3.5 w-3.5" />
              Active Devices ({sessions.length})
            </div>
            <div className="space-y-2">
              {sessions.map((s) => {
                const isCurrent = s.id === currentSessionId;
                return (
                  <div
                    key={s.id}
                    className="flex items-center justify-between rounded-xl border border-slate-200 bg-[#f6f7f9] px-3.5 py-2.5 dark:border-slate-800 dark:bg-[#121318]"
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2 text-sm font-medium text-slate-900 dark:text-slate-100">
                        <span className="truncate">{s.label || 'Web Session'}</span>
                        {isCurrent && (
                          <span className="rounded-full bg-blue-100 px-2 py-0.5 text-[10px] text-blue-700 dark:bg-blue-500/20 dark:text-blue-300">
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
                        className="rounded-lg p-1.5 text-slate-400 hover:bg-slate-200 hover:text-rose-600 dark:hover:bg-slate-800 dark:hover:text-rose-400"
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

        <div className="flex items-center justify-end border-t border-slate-200 px-5 py-3.5 dark:border-slate-800">
          <button
            onClick={onLogout}
            className="inline-flex items-center gap-2 rounded-xl border border-rose-300 bg-rose-50 px-4 py-2 text-xs font-medium text-rose-700 hover:bg-rose-100 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300 dark:hover:bg-rose-500/20"
          >
            <LogOut className="h-4 w-4" />
            Sign Out
          </button>
        </div>
      </div>
    </div>
  );
}
