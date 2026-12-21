import { useEffect, useState } from 'react';
import { Lock, MessageSquare, ShieldCheck, AlertCircle, Moon, Sun } from 'lucide-react';
import { api, APIError } from '../api/client';
import type { ResolvedTheme } from '../store/theme';

interface LoginScreenProps {
  resolvedTheme: ResolvedTheme;
  onToggleTheme: () => void;
  onLoggedIn: () => void;
}

export function LoginScreen({ resolvedTheme, onToggleTheme, onLoggedIn }: LoginScreenProps) {
  const [password, setPassword] = useState('');
  const [label, setLabel] = useState('');
  const [error, setError] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [health, setHealth] = useState<{
    status: string;
    daemon_connected: boolean;
    password_set: boolean;
  } | null>(null);

  useEffect(() => {
    api
      .health()
      .then(setHealth)
      .catch(() => setHealth(null));
  }, []);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!password) return;
    setError('');
    setSubmitting(true);
    try {
      await api.login(password, label.trim() || undefined);
      onLoggedIn();
    } catch (err) {
      if (err instanceof APIError) {
        setError(err.message);
      } else {
        setError('Unable to connect to SignalRelay server.');
      }
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="relative flex h-full w-full items-center justify-center bg-[#f6f7f9] p-4 dark:bg-[#121318]">
      <button
        type="button"
        onClick={onToggleTheme}
        title={resolvedTheme === 'dark' ? 'Switch to light mode' : 'Switch to dark mode'}
        className="absolute top-[calc(1rem+env(safe-area-inset-top,0px))] right-4 rounded-xl border border-slate-200 bg-white p-2.5 text-slate-600 shadow-xs transition hover:bg-slate-50 hover:text-slate-900 dark:border-slate-800 dark:bg-[#1b1d24] dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
      >
        {resolvedTheme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
      </button>

      <div className="w-full max-w-md rounded-2xl border border-slate-200 bg-white p-8 shadow-xl dark:border-slate-800 dark:bg-[#1b1d24] dark:shadow-2xl">
        <div className="mb-6 flex flex-col items-center text-center">
          <div className="mb-4 flex h-14 w-14 items-center justify-center rounded-2xl bg-[#2c6bed] shadow-lg shadow-blue-500/20">
            <MessageSquare className="h-7 w-7 text-white" />
          </div>
          <h1 className="text-2xl font-semibold tracking-tight text-slate-900 dark:text-white">
            SignalRelay
          </h1>
          <p className="mt-1 text-sm text-slate-500 dark:text-slate-400">
            Sign in to your self-hosted macOS Signal bridge
          </p>
        </div>

        {health && !health.password_set && (
          <div className="mb-5 flex items-start gap-2.5 rounded-xl border border-amber-300 bg-amber-50 p-3.5 text-xs text-amber-900 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-200">
            <AlertCircle className="mt-0.5 h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400" />
            <div>
              No admin password configured yet. Run{' '}
              <code className="rounded bg-amber-200/60 px-1 py-0.5 font-mono dark:bg-black/30">
                signal-relay init
              </code>{' '}
              on your Mac host first.
            </div>
          </div>
        )}

        <form onSubmit={handleSubmit} className="space-y-4">
          <div>
            <label className="mb-1.5 block text-xs font-medium text-slate-700 dark:text-slate-300">
              Password
            </label>
            <div className="relative">
              <Lock className="pointer-events-none absolute top-1/2 left-3.5 h-4 w-4 -translate-y-1/2 text-slate-400 dark:text-slate-500" />
              <input
                type="password"
                autoFocus
                autoComplete="current-password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder="Enter your SignalRelay password"
                className="w-full rounded-xl border border-slate-300 bg-[#f6f7f9] py-2.5 pr-3.5 pl-10 text-sm text-slate-900 placeholder-slate-400 outline-none focus:border-blue-500 focus:bg-white focus:ring-2 focus:ring-blue-500/20 dark:border-slate-700 dark:bg-[#121318] dark:text-white dark:placeholder-slate-500 dark:focus:bg-[#121318]"
              />
            </div>
          </div>

          <div>
            <label className="mb-1.5 block text-xs font-medium text-slate-600 dark:text-slate-400">
              Device label <span className="text-slate-400 dark:text-slate-500">(optional)</span>
            </label>
            <input
              type="text"
              value={label}
              onChange={(e) => setLabel(e.target.value)}
              placeholder="e.g. Work Laptop, iPhone PWA"
              className="w-full rounded-xl border border-slate-300 bg-[#f6f7f9] px-3.5 py-2.5 text-sm text-slate-900 placeholder-slate-400 outline-none focus:border-blue-500 focus:bg-white focus:ring-2 focus:ring-blue-500/20 dark:border-slate-700 dark:bg-[#121318] dark:text-white dark:placeholder-slate-500 dark:focus:bg-[#121318]"
            />
          </div>

          {error && (
            <div className="rounded-xl border border-rose-300 bg-rose-50 px-3.5 py-2.5 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
              {error}
            </div>
          )}

          <button
            type="submit"
            disabled={submitting || !password}
            className="w-full rounded-xl bg-[#2c6bed] py-2.5 text-sm font-medium text-white transition hover:bg-blue-600 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {submitting ? 'Signing in...' : 'Sign In'}
          </button>
        </form>

        <div className="mt-6 flex items-center justify-between border-t border-slate-200 pt-4 text-xs text-slate-500 dark:border-slate-800">
          <span className="flex items-center gap-1.5">
            <ShieldCheck className="h-3.5 w-3.5 text-emerald-600 dark:text-emerald-400" />
            End-to-end TLS session
          </span>
          <span className="flex items-center gap-1.5">
            <span
              className={`h-2 w-2 rounded-full ${
                health?.status === 'ok' ? 'bg-emerald-500 dark:bg-emerald-400' : 'bg-rose-500 dark:bg-rose-400'
              }`}
            />
            {health?.status === 'ok' ? 'Server online' : 'Server unreachable'}
          </span>
        </div>
      </div>
    </div>
  );
}
