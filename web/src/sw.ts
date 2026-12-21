/// <reference lib="webworker" />
import { clientsClaim } from 'workbox-core';
import { precacheAndRoute } from 'workbox-precaching';

declare let self: ServiceWorkerGlobalScope;

self.skipWaiting();
clientsClaim();

// Precache static app shell assets only (never caches authenticated /api/v1/ responses).
precacheAndRoute(self.__WB_MANIFEST);

interface PushPayload {
  title?: string;
  body?: string;
  conversation_id?: string;
  message_id?: number;
  tag?: string;
  unread_count?: number;
  timestamp?: number;
}

self.addEventListener('push', (event) => {
  if (!event.data) return;
  let data: PushPayload = {};
  try {
    data = event.data.json() as PushPayload;
  } catch {
    data = { title: 'SignalRelay', body: event.data.text() };
  }

  const title = data.title || 'SignalRelay';
  const options: NotificationOptions & { renotify?: boolean } = {
    body: data.body || 'New message',
    icon: '/icons/icon-192.png',
    badge: '/icons/icon-192.png',
    tag: data.tag || data.conversation_id || 'signal-relay',
    renotify: true,
    data: {
      conversation_id: data.conversation_id || '',
    },
  };

  event.waitUntil(
    (async () => {
      await self.registration.showNotification(title, options);
      if ('setAppBadge' in self.navigator && typeof data.unread_count === 'number') {
        try {
          await (self.navigator as any).setAppBadge(data.unread_count);
        } catch {
          // ignore badge errors on unsupported platforms
        }
      }
    })(),
  );
});

self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  const convId = (event.notification.data?.conversation_id as string) || '';
  const targetUrl = convId ? `/?chat=${encodeURIComponent(convId)}` : '/';

  event.waitUntil(
    (async () => {
      const windowClients = await self.clients.matchAll({
        type: 'window',
        includeUncontrolled: true,
      });
      for (const client of windowClients) {
        if ('focus' in client) {
          await client.focus();
          if (convId) {
            client.postMessage({ type: 'OPEN_CONVERSATION', conversationId: convId });
          }
          return;
        }
      }
      await self.clients.openWindow(targetUrl);
    })(),
  );
});
