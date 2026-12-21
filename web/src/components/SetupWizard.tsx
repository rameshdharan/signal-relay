import { useEffect, useState } from 'react';
import { QRCodeSVG } from 'qrcode.react';
import { RefreshCw, Smartphone, CheckCircle2, AlertTriangle, LogOut } from 'lucide-react';
import { api } from '../api/client';
import type { SetupStatus } from '../types';

interface SetupWizardProps {
  status: SetupStatus;
  onLinked: () => void;
  onLogout: () => void;
}

export function SetupWizard({ status, onLinked, onLogout }: SetupWizardProps) {
  const [linkUri, setLinkUri] = useState('');
  const [deviceName, setDeviceName] = useState(status.device_name || 'SignalRelay');
  const [loading, setLoading] = useState(false);
  const [waitingScan, setWaitingScan] = useState(false);
  const [error, setError] = useState('');

  const startLinking = async () => {
    setError('');
    setLoading(true);
    setWaitingScan(false);
    setLinkUri('');
    try {
      const res = await api.linkStart();
      setLinkUri(res.device_link_uri);
      setLoading(false);
      setWaitingScan(true);

      // Immediately wait for finishLink on the backend while the user scans the QR code
      await api.linkFinish(res.device_link_uri, deviceName);
      onLinked();
    } catch (err) {
      setLoading(false);
      setWaitingScan(false);
      setError(err instanceof Error ? err.message : 'Linking failed or timed out.');
    }
  };

  useEffect(() => {
    if (status.daemon_connected && !status.linked) {
      void startLinking();
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [status.daemon_connected]);

  return (
    <div className="flex h-full w-full items-center justify-center overflow-y-auto bg-[#121318] p-4">
      <div className="w-full max-w-lg rounded-2xl border border-slate-800 bg-[#1b1d24] p-8 shadow-2xl">
        <div className="mb-6 flex items-center justify-between">
          <div className="flex items-center gap-3">
            <div className="flex h-11 w-11 items-center justify-center rounded-xl bg-blue-600/20 text-blue-400">
              <Smartphone className="h-6 w-6" />
            </div>
            <div>
              <h1 className="text-lg font-semibold text-white">Link Signal Account</h1>
              <p className="text-xs text-slate-400">
                Uses 1 linked device slot alongside Signal Desktop
              </p>
            </div>
          </div>
          <button
            onClick={onLogout}
            className="rounded-lg p-2 text-slate-400 hover:bg-slate-800 hover:text-white"
            title="Sign out"
          >
            <LogOut className="h-4 w-4" />
          </button>
        </div>

        {!status.daemon_connected ? (
          <div className="rounded-xl border border-amber-500/30 bg-amber-500/10 p-4 text-sm text-amber-200">
            <div className="flex items-center gap-2 font-medium">
              <AlertTriangle className="h-4 w-4 text-amber-400" />
              Waiting for signal-cli daemon...
            </div>
            <p className="mt-1.5 text-xs text-amber-200/80">
              Ensure <code className="rounded bg-black/30 px-1">signal-cli</code> is installed on
              your macOS host and check server logs.
            </p>
          </div>
        ) : (
          <div className="space-y-6">
            <div className="flex flex-col items-center justify-center rounded-2xl bg-white p-6">
              {linkUri ? (
                <QRCodeSVG value={linkUri} size={220} level="M" />
              ) : (
                <div className="flex h-[220px] w-[220px] items-center justify-center text-sm text-slate-500">
                  {loading ? 'Generating QR code...' : 'Click Generate QR to begin'}
                </div>
              )}
            </div>

            {waitingScan && (
              <div className="flex items-center justify-center gap-2 text-xs text-blue-400">
                <RefreshCw className="h-3.5 w-3.5 animate-spin" />
                Waiting for you to scan the QR code on your phone...
              </div>
            )}

            <ol className="space-y-2 rounded-xl border border-slate-800 bg-[#121318] p-4 text-xs text-slate-300">
              <li className="flex items-start gap-2">
                <span className="font-semibold text-blue-400">1.</span>
                Open Signal on your phone (iOS or Android).
              </li>
              <li className="flex items-start gap-2">
                <span className="font-semibold text-blue-400">2.</span>
                Go to <strong>Settings → Linked Devices → Link New Device</strong>.
              </li>
              <li className="flex items-start gap-2">
                <span className="font-semibold text-blue-400">3.</span>
                Point your phone camera at the QR code above and confirm.
              </li>
            </ol>

            <div className="flex items-center gap-3">
              <input
                type="text"
                value={deviceName}
                onChange={(e) => setDeviceName(e.target.value)}
                placeholder="Linked device name"
                className="flex-1 rounded-xl border border-slate-700 bg-[#121318] px-3.5 py-2 text-sm text-white outline-none focus:border-blue-500"
              />
              <button
                onClick={startLinking}
                disabled={loading}
                className="inline-flex items-center gap-2 rounded-xl bg-[#2c6bed] px-4 py-2 text-sm font-medium text-white hover:bg-blue-600 disabled:opacity-50"
              >
                <RefreshCw className={`h-4 w-4 ${loading ? 'animate-spin' : ''}`} />
                Refresh QR
              </button>
            </div>

            {error && (
              <div className="rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-300">
                {error}
              </div>
            )}

            <div className="flex items-center justify-between pt-2 text-xs text-slate-500">
              <span className="flex items-center gap-1.5">
                <CheckCircle2 className="h-3.5 w-3.5 text-emerald-400" />
                signal-cli connected
              </span>
              <button
                onClick={onLinked}
                className="text-slate-400 underline-offset-2 hover:text-white hover:underline"
              >
                Already linked? Skip →
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
