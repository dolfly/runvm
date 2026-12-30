// All /api/* calls in one place, with a single 401 → login-page path (§7.1).

export class ApiError extends Error {
  status: number;
  detail?: string;
  constructor(status: number, message: string, detail?: string) {
    super(message);
    this.status = status;
    this.detail = detail;
  }
}

type UnauthorizedHandler = () => void;
let onUnauthorized: UnauthorizedHandler = () => {};

export function setUnauthorizedHandler(fn: UnauthorizedHandler): void {
  onUnauthorized = fn;
}

async function req(method: string, url: string, body?: unknown): Promise<any> {
  const opts: RequestInit = { method, credentials: "same-origin" };
  if (body instanceof FormData) {
    opts.body = body;
  } else if (body !== undefined) {
    opts.headers = { "Content-Type": "application/json" };
    opts.body = JSON.stringify(body);
  }
  const resp = await fetch(url, opts);
  if (resp.status === 401) {
    onUnauthorized();
    throw new ApiError(401, "unauthorized");
  }
  const text = await resp.text();
  let data: any = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = text;
  }
  if (!resp.ok) {
    const msg = typeof data === "string" ? data : data?.error ?? data?.message ?? (text || resp.statusText);
    throw new ApiError(resp.status, String(msg), String(msg));
  }
  return data;
}

export const api = {
  login(username: string, password: string): Promise<{ ok: boolean }> {
    return req("POST", "/api/login", { username, password });
  },
  logout(): Promise<{ ok: boolean }> {
    return req("POST", "/api/logout", {});
  },
  status(): Promise<Status> {
    return req("GET", "/api/status");
  },
  resources(): Promise<{ resources: ResourceEntry[]; namespaces?: NamespaceEntry[] }> {
    return req("GET", "/api/resources");
  },
  read(uri: string): Promise<{ uri: string; mimeType: string; text?: string; blob?: string }> {
    return req("GET", `/api/resources/read?uri=${encodeURIComponent(uri)}`);
  },
  write(name: string, content: string): Promise<any> {
    return req("PUT", "/api/resources/file", { name, content });
  },
  upload(file: File, target: string): Promise<any> {
    const fd = new FormData();
    fd.append("file", file);
    if (target) fd.append("target", target);
    return req("POST", "/api/upload", fd);
  },
  mkdir(name: string): Promise<any> {
    return req("POST", "/api/resources/mkdir", { name });
  },
  rename(name: string, dest: string): Promise<any> {
    return req("POST", "/api/resources/rename", { name, dest });
  },
  remove(name: string): Promise<any> {
    return req("POST", "/api/resources/delete", { name });
  },
  copy(name: string, dest: string): Promise<any> {
    return req("POST", "/api/resources/copy", { name, dest });
  },
  move(name: string, dest: string): Promise<any> {
    return req("POST", "/api/resources/move", { name, dest });
  },
  archiveList(name: string): Promise<{ entries: ArchiveEntry[] }> {
    return req("GET", `/api/archive/list?name=${encodeURIComponent(name)}`);
  },
  archiveRead(name: string, entry: string): Promise<{ name: string; size: number; mimeType: string; text?: string; blob?: string }> {
    return req("GET", `/api/archive/read?name=${encodeURIComponent(name)}&entry=${encodeURIComponent(entry)}`);
  },
  archiveExtract(name: string, dest: string): Promise<{ extracted: number }> {
    return req("POST", "/api/archive/extract", { name, dest });
  },
  documentPreview(name: string): Promise<{ kind: string; html: string }> {
    return req("GET", `/api/document/preview?name=${encodeURIComponent(name)}`);
  },
  documentRead(name: string): Promise<DocumentPayload> {
    return req("GET", `/api/document/read?name=${encodeURIComponent(name)}`);
  },
  documentSave(name: string, payload: { paragraphs?: string[]; grid?: string[][] }): Promise<any> {
    return req("PUT", "/api/document/save", { name, ...payload });
  },
  debugCatalog(): Promise<any> {
    return req("GET", "/api/debug/catalog");
  },
  debugLint(): Promise<any> {
    return req("GET", "/api/debug/lint");
  },
  debug(raw: unknown): Promise<any> {
    return req("POST", "/api/debug", raw);
  },
  flags(): Promise<{ flags: FlagEntry[] }> {
    return req("GET", "/api/flags");
  },
  setFlag(name: string, value: unknown): Promise<{ ok: boolean; flag: FlagEntry }> {
    return req("PUT", "/api/flags", { name, value });
  },
  closeSessions(
    items: { backend: string; session: string }[],
  ): Promise<{ closed: number; results: CloseSessionResult[] }> {
    return req("POST", "/api/sessions/close", { sessions: items });
  },
  liveCreate(target: string): Promise<{ url: string; token: string; target: string; expires_at: string }> {
    return req("POST", "/api/live/create", { target });
  },
  liveRevoke(token: string): Promise<{ ok: boolean }> {
    return req("POST", "/api/live/revoke", { token });
  },
};

// --- types (mirror the backend shapes) ---

export interface ResourceEntry {
  uri: string;
  name?: string;
  description?: string;
  mimeType?: string;
  size?: number;
  writable?: boolean;
  namespace?: string;
  sha256?: string;
  mod_time?: string;
  dir?: boolean;
}

// ArchiveEntry is one member of an archive, as listed by /api/archive/list.
export interface ArchiveEntry {
  name: string;
  size: number;
  dir?: boolean;
}

// DocumentPayload is the editable payload for a docx (paragraphs) or xlsx
// (grid) returned by /api/document/read.
export interface DocumentPayload {
  kind: string;
  paragraphs?: string[];
  grid?: string[][];
}

// NamespaceEntry is one top-level group in the resource browser tree: a file
// group (user, resources) or a read-only group (agent, system) with children.
export interface NamespaceEntry {
  name: string;
  kind: "files" | "readonly";
  writable: boolean;
  children?: NamespaceChild[];
}

// NamespaceChild is one read-only node under agent/ or system/.
export interface NamespaceChild {
  uri: string;
  name: string;
  description?: string;
  mimeType?: string;
  writable: boolean;
  namespace?: string;
}

export interface Status {
  version: string;
  go: string;
  os: string;
  arch: string;
  android: { sessions: number; assets: string; assets_ok: boolean };
  ios: { sessions: number; scope: string };
  h5: { sessions: number };
  limits: { max_sessions: number; idle_timeout: string };
  sessions: {
    android: AndroidSession[];
    ios: IosSession[];
    h5: H5Session[];
  };
  reclaimed: Reclaimed[];
  monitor: Monitor;
}

// Monitor mirrors runvm://system/monitor: live session count plus the
// cumulative in-memory counters (reset on restart).
export interface Monitor {
  active_sessions: number;
  total_sessions: number;
  total_calls: number;
  reclaimed: number;
}

export interface AndroidSession {
  session: string;
  target: string;
  engine: string;
  pool: number;
  last_used: string;
  engines: { in_use: number; idle: number; created: number };
}

// IosSession is one live iOS dylib session (DO-727): the dylib path (target),
// the engine backend and the engine pool counters for the detail panel.
export interface IosSession {
  session: string;
  target: string;
  engine: string;
  pool: number;
  last_used: string;
  engines: { in_use: number; idle: number; created: number };
}

// CloseSessionResult is one per-item outcome of /api/sessions/close.
export interface CloseSessionResult {
  backend: string;
  session: string;
  error?: string;
}

export interface H5Session {
  session: string;
  target: string;
  last_used: string;
  state: string;
  profile: string;
  ephemeral: boolean;
}

export interface Reclaimed {
  session: string;
  backend: string;
  reason: string;
  at: string;
}

// FlagEntry is one runvm://system/flags entry (DO-719): a runtime configuration
// value with the type, mutability boundary and persistence annotation.
export interface FlagEntry {
  name: string;
  value: unknown;
  type: string;
  mutability: "runtime" | "restart" | "locked";
  persistent: boolean;
  description?: string;
  startup?: unknown;
}

export interface ToolInfo {
  name: string;
  description: string;
  inputSchema: any;
  callable?: boolean;
  mutating?: boolean;
}

// base64 (with possible padding) → Uint8Array
export function b64ToBytes(b64: string): Uint8Array<ArrayBuffer> {
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

export function blobURL(b64: string, mime: string): string {
  const bytes = b64ToBytes(b64);
  const blob = new Blob([bytes], { type: mime || "application/octet-stream" });
  return URL.createObjectURL(blob);
}

// loadTools reads the runvm://agent/tools catalog through resources/read, so the
// tool pages can never drift from what the MCP server actually advertises.
export async function loadTools(): Promise<ToolInfo[]> {
  const r = await api.read("runvm://agent/tools");
  const parsed = JSON.parse(r.text || "{}");
  return (parsed.tools || []) as ToolInfo[];
}
