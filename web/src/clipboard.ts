// The panel is often opened as http://<server address>:7171, where browsers
// leave out navigator.clipboard (and crypto.randomUUID). Copying has to work
// there too: it's how the backup key and install commands leave the panel.
export async function copyText(text: string): Promise<void> {
  if (navigator.clipboard) return navigator.clipboard.writeText(text);
  const focused = document.activeElement as HTMLElement | null;
  const area = document.createElement("textarea");
  area.value = text;
  area.readOnly = true;
  area.style.cssText = "position:fixed;top:0;opacity:0";
  // Outside an open dialog nothing can take the focus.
  (focused?.closest("dialog, [role=dialog]") ?? document.body).append(area);
  area.select();
  const copied = document.execCommand("copy");
  area.remove();
  focused?.focus();
  if (!copied) throw new Error("The browser refused to copy. Select the text and copy it by hand.");
}
