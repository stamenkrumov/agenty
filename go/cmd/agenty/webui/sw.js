// agenty web UI — service worker (LOCA-126, doop frame 42).
//
// In-tab delivery, NOT Web Push: while a tab is open the page polls the event
// stream (/api/notify/events) and messages this worker to SHOW the
// notification — the worker context is the one that owns the click and keeps
// working while the page is in the background. There is no push relay: a
// closed tab means the event simply waits in events.log until a tab opens
// again, and the Notifications screen says so in as many words.
//
// The worker holds no secrets and never fetches the API itself — the page
// (already signed in) decides what passes the filter and only then messages.

'use strict';

self.addEventListener('install', () => {
  // Take over promptly: a stale worker rendering notifications for a
  // previous app.js is worse than a one-reload gap.
  self.skipWaiting();
});

self.addEventListener('activate', (event) => {
  event.waitUntil(self.clients.claim());
});

// The page-side protocol: {type:'agenty-notify', title, body, tag, url}.
// Anything else is ignored — the worker is a dumb display for this one shape.
self.addEventListener('message', (event) => {
  const d = event.data || {};
  if (d.type !== 'agenty-notify' || !d.title) return;
  const opts = {
    body: typeof d.body === 'string' ? d.body : '',
    tag: typeof d.tag === 'string' && d.tag ? d.tag : 'agenty',
    data: { url: typeof d.url === 'string' && d.url ? d.url : '/ui/notifications' },
  };
  event.waitUntil(self.registration.showNotification(d.title, opts));
});

// Frame 42: clicking a notification opens the screen it came from — a tab
// already on that screen is brought forward, anything else opens the target.
self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  const url = (event.notification.data && event.notification.data.url) || '/ui/notifications';
  event.waitUntil((async () => {
    const list = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    for (const c of list) {
      try {
        if (c.url && new URL(c.url).pathname === url && 'focus' in c) {
          await c.focus();
          return;
        }
      } catch (e) { /* not a URL we can judge: not ours to focus */ }
    }
    await self.clients.openWindow(url);
  })());
});