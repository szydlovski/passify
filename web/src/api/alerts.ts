import { call } from "./client";

export type AlertChannel = "push" | "email" | "webhook" | "discord" | "telegram";
export interface AlertResult { channel: AlertChannel; target: string; ok: boolean; error?: string }
export interface AlertSent { kind: string; severity: string; title: string; message: string; link?: string; at: string; results: AlertResult[]; error?: string }
export interface PushDevice { id: string; label: string; service: string; endpointHash: string; createdAt: string; lastSentAt?: string; lastError?: string }
export interface SMTPSettings { host: string; port: number; username: string; password?: string; security: "starttls" | "tls" | "none" }
export interface EmailSettings { provider: "smtp" | "resend"; from: string; to: string[]; smtp?: SMTPSettings; resendApiKey?: string }

export interface Alerts {
  pushPublicKey: string; devices: PushDevice[];
  email?: Omit<EmailSettings, "smtp" | "resendApiKey"> & { smtp?: Omit<SMTPSettings, "password"> & { hasPassword: boolean }; hasResendApiKey: boolean };
  discordUrl: string; telegram?: { chat: string; hasBot: boolean }; serverOffline: boolean; certificates: boolean;
  webhookUrl: string; failedOperations: boolean; diskFreePercent: number;
  cpuPercent: number; memoryPercent: number; restarts: boolean; recent: AlertSent[];
}

export type AlertsInput = { email: EmailSettings | null; webhookUrl: string; failedOperations: boolean; diskFreePercent: number; cpuPercent: number; memoryPercent: number; restarts: boolean; discordUrl: string; telegram: { botToken?: string; chat: string } | null; serverOffline: boolean; certificates: boolean };

export interface AlertTest { results: AlertResult[]; delivered: number; failed: number }

export const alertsApi = {
  alerts: () => call<Alerts>("GET", "/system/alerts"),
  // What is left out keeps its value.
  setAlerts: (body: Partial<AlertsInput>) => call<Alerts>("PUT", "/system/alerts", body),
  testAlert: (only: { channel?: AlertChannel; device?: string } = {}) => call<AlertTest>("POST", "/system/alerts/test", only),
  subscribePush: (sub: PushSubscriptionJSON) => call<PushDevice>("POST", "/system/alerts/devices", sub),
  unsubscribePush: (id: string) => call<void>("DELETE", `/system/alerts/devices/${encodeURIComponent(id)}`),
};
