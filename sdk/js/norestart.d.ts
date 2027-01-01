export type AckStatus = "ok" | "partial" | "error" | "restart_required";

export interface NorestartEvent {
  schema_version: number;
  id: number;
  revision: number;
  type: string;
  app?: string;
  event?: string;
  paths?: string[];
  timestamp: string;
}

export interface ConnectOptions {
  url?: string;
  socketPath?: string;
  app?: string;
  token?: string;
  reconnectMs?: number;
  maxBackoffMs?: number;
  onChange?: (event: NorestartEvent) => AckStatus | void | Promise<AckStatus | void>;
  onError?: (err: unknown) => void;
}

export interface NorestartClient {
  ack(status?: AckStatus, message?: string): Promise<void>;
  close(): void;
}

export const STATUS_OK: "ok";
export const STATUS_PARTIAL: "partial";
export const STATUS_ERROR: "error";
export const STATUS_RESTART_REQUIRED: "restart_required";

export function connect(options?: ConnectOptions): NorestartClient;
