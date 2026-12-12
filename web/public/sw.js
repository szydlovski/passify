// Passify's service worker: it only shows notifications. It does not
// cache anything, so the panel always shows the server's current state.

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

self.addEventListener("push", (e) => {
  let d = {};
  try {
    d = e.data ? e.data.json() : {};
  } catch {
    d = { title: "Passify", body: e.data ? e.data.text() : "" };
  }
  const critical = d.severity === "critical";
  // A renamed instance says which one is talking.
  const title = d.instance && d.instance !== "Passify" ? `${d.instance}: ${d.title || "alert"}` : d.title || "Passify";
  e.waitUntil(
    self.registration.showNotification(title, {
      body: d.body || "",
      icon: "/brand/icon-192.png",
      badge: "/badge-96.png",
      tag: d.kind === "test" ? undefined : d.kind,
      renotify: !!d.kind && d.kind !== "test",
      requireInteraction: critical,
      data: { url: d.url || "/" },
    }),
  );
});

self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  const target = new URL(e.notification.data?.url || "/", self.location.origin);
  // Links to another host (a different panel domain) open as they are.
  const href = target.origin === self.location.origin ? target.pathname + target.search : target.href;
  e.waitUntil(
    self.clients.matchAll({ type: "window", includeUncontrolled: true }).then((wins) => {
      for (const w of wins) {
        if (new URL(w.url).origin === self.location.origin && "focus" in w) {
          if (target.origin === self.location.origin) w.navigate(href);
          return w.focus();
        }
      }
      return self.clients.openWindow(href);
    }),
  );
});
