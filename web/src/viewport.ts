// The on-screen keyboard covers the page instead of shrinking it, so a
// bottom sheet would end up behind it. The part that is really visible goes
// into two CSS variables that dialogs use on a phone (styles.css).
export function trackVisibleArea() {
  const v = window.visualViewport;
  if (!v) return;
  const root = document.documentElement.style;
  const update = () => {
    // Zoomed in with two fingers: the whole page is still there.
    if (v.scale > 1.01) return;
    root.setProperty("--seen", `${Math.round(v.height)}px`);
    root.setProperty("--seen-top", `${Math.round(v.offsetTop)}px`);
  };
  v.addEventListener("resize", update);
  v.addEventListener("scroll", update);
  update();
}
