// registerServiceWorker runs once at startup. The worker only shows
// notifications; it caches nothing.
export function registerServiceWorker() {
  if (!("serviceWorker" in navigator) || !window.isSecureContext) return;
  navigator.serviceWorker.register("/sw.js").catch(() => {});
}
