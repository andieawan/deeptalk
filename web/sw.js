// Service worker Walkie: menampilkan notifikasi dan membuka aplikasi saat notifikasi diketuk.
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", e => e.waitUntil(self.clients.claim()));

self.addEventListener("push", e => {
  let d = {};
  try { d = e.data ? e.data.json() : {}; } catch (er) { d = {title: "Walkie", body: e.data ? e.data.text() : ""}; }
  e.waitUntil(self.registration.showNotification(d.title || "Walkie", {
    body: d.body || "", icon: "/icon-192.png", badge: "/icon-192.png", tag: d.tag || undefined,
    renotify: !!d.tag, vibrate: [80, 60, 80], data: {url: d.url || "/"}
  }));
});

self.addEventListener("notificationclick", e => {
  e.notification.close();
  const url = new URL((e.notification.data && e.notification.data.url) || "/", self.location.origin);
  if (url.origin !== self.location.origin) return;
  e.waitUntil((async () => {
    const list = await self.clients.matchAll({type: "window", includeUncontrolled: true});
    for (const c of list) {
      if (new URL(c.url).origin === url.origin) { await c.focus(); return c.navigate(url.href); }
    }
    return self.clients.openWindow(url.href);
  })());
});
