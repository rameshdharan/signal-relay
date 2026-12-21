import { useEffect, useState } from 'react';
import { Bookmark, Users } from 'lucide-react';

const PALETTE = [
  'bg-blue-600',
  'bg-emerald-600',
  'bg-violet-600',
  'bg-amber-600',
  'bg-rose-600',
  'bg-cyan-600',
  'bg-indigo-600',
  'bg-teal-600',
];

function hashColor(seed: string): string {
  let h = 0;
  for (let i = 0; i < seed.length; i++) {
    h = (h * 31 + seed.charCodeAt(i)) | 0;
  }
  return PALETTE[Math.abs(h) % PALETTE.length];
}

function getInitials(name: string): string {
  const cleaned = name.trim();
  if (!cleaned) return '?';
  const parts = cleaned.split(/\s+/);
  if (parts.length >= 2) {
    return (parts[0][0] + parts[1][0]).toUpperCase();
  }
  return cleaned.slice(0, 2).toUpperCase();
}

interface AvatarProps {
  id: string;
  name: string;
  type?: 'direct' | 'group' | 'note_to_self';
  avatarUrl?: string;
  size?: 'sm' | 'md' | 'lg';
}

export function Avatar({ id, name, type = 'direct', avatarUrl, size = 'md' }: AvatarProps) {
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    setFailed(false);
  }, [avatarUrl]);

  const dims =
    size === 'sm'
      ? 'h-8 w-8 text-xs'
      : size === 'lg'
        ? 'h-12 w-12 text-base'
        : 'h-10 w-10 text-sm';

  if (type === 'note_to_self') {
    return (
      <div
        className={`${dims} flex shrink-0 items-center justify-center rounded-full bg-blue-50 text-blue-600 ring-1 ring-blue-200 dark:bg-blue-600/20 dark:text-blue-400 dark:ring-blue-500/30`}
      >
        <Bookmark className="h-4 w-4" />
      </div>
    );
  }

  if (avatarUrl && !failed) {
    return (
      <div className={`${dims} shrink-0 overflow-hidden rounded-full bg-slate-200 select-none dark:bg-slate-800`}>
        <img
          src={avatarUrl}
          alt={name}
          loading="lazy"
          onError={() => setFailed(true)}
          className="h-full w-full object-cover"
        />
      </div>
    );
  }

  return (
    <div
      className={`${dims} ${hashColor(id || name)} flex shrink-0 items-center justify-center rounded-full font-semibold text-white select-none`}
    >
      {type === 'group' ? <Users className="h-4 w-4" /> : getInitials(name)}
    </div>
  );
}
