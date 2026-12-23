import { Help } from "./ui";

export interface Chat { discordUrl: string; botToken: string; chat: string }

// ChatFields: the Discord and Telegram part of the notification settings.
export function ChatFields({ v, set, hasBot }: { v: Chat; set: (p: Partial<Chat>) => void; hasBot: boolean }) {
  return (
    <>
      <label className="field"><span>Discord Webhook URL <span className="faint">(optional)</span></span>
        <input className="input mono" value={v.discordUrl} onChange={(e) => set({ discordUrl: e.target.value.trim() })} placeholder="https://discord.com/api/webhooks/…" />
        <small>In Discord: channel settings → Integrations → Webhooks.</small></label>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "2 1 220px" }}><span>Telegram Bot Token <span className="faint">(optional)</span></span>
          <input className="input mono" type="password" autoComplete="off" value={v.botToken} onChange={(e) => set({ botToken: e.target.value.trim() })} placeholder={hasBot ? "unchanged" : "123456789:AA…"} /></label>
        <label className="field" style={{ flex: "1 1 160px" }}><span>Telegram Chat <Help>
          Create a bot with @BotFather and send it a message, or add it to a group. The chat is that chat's number, or @name for a public channel. Clear it to turn Telegram off.
        </Help></span>
          <input className="input mono" value={v.chat} onChange={(e) => set({ chat: e.target.value.trim() })} placeholder="-1001234567890" /></label>
      </div>
    </>
  );
}
