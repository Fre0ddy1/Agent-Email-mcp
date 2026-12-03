export interface Account {
  id: string
  email: string
  display_name: string
  kind: string
  preset: string
  imap_host: string
  imap_port: number
  imap_tls: string
  smtp_host: string
  smtp_port: number
  smtp_tls: string
  username: string
  has_secret: boolean
  save_sent_copy: boolean
  allow_send: boolean
  allow_delete: boolean
  poll_folders: string[]
  idle_refresh_sec: number
  poll_interval_sec: number
  insecure_skip_verify: boolean
  enabled: boolean
  status: string
  last_error: string
  last_sync_at: string
  message_count?: number
  server_messages?: number
}

export interface FolderInfo {
  id: number
  account_id: string
  name: string
  delimiter: string
  special_use: string
  attributes: string[]
  uidvalidity: number
  last_uid: number
  uidnext: number
  num_messages: number
  num_unseen: number
  indexed_count: number
  baselined: boolean
  updated_at: string
}

export interface SyncProgress {
  account_id: string
  folder: string
  running: boolean
  mode: string
  processed: number
  total: number
  indexed: number
  error?: string
  updated_at: string
}

export interface MailAddress {
  name?: string
  address: string
}

export interface AttachmentInfo {
  id?: string
  part_id: string
  filename: string
  content_type: string
  size: number
  content_id?: string
  inline?: boolean
}

export interface IndexedMessage {
  id: string
  account_id: string
  folder: string
  uidvalidity: number
  uid: number
  message_id: string
  from: MailAddress
  to: MailAddress[]
  cc?: MailAddress[]
  subject: string
  date: string
  snippet: string
  flags: string[]
  is_unread: boolean
  is_flagged: boolean
  has_attachments: boolean
  size: number
  attachments?: AttachmentInfo[]
}

export interface MessageDetailResponse {
  message: IndexedMessage
  attachments: AttachmentInfo[]
  text_body: string
  html_body: string
  raw_headers: string
  body_error?: string
}

export interface LogEntry {
  time: string
  level: string
  msg: string
  attrs?: Record<string, string>
}

export interface DBStats {
  db_bytes: number
  free_bytes: number
  messages_count: number
  events_count: number
  deliveries_count: number
}

export interface Preset {
  id: string
  label: string
  domains: string[] | null
  imap_host: string
  imap_port: number
  imap_tls: string
  smtp_host: string
  smtp_port: number
  smtp_tls: string
  save_sent_copy: boolean
  idle_refresh_sec: number
  note: string
}

export interface TokenRecord {
  id: string
  name: string
  token_prefix: string
  accounts: string[]
  tools: string[]
  webhook_target_id: string
  send_rate_per_hour: number
  recipient_allowlist: string[]
  enabled: boolean
  last_used_at: string
  created_at: string
}

export interface WebhookTarget {
  id: string
  name: string
  kind: 'generic' | 'openclaw' | 'custom'
  url: string
  has_secret: boolean
  config_json: string
  enabled: boolean
}

export interface RuleMatch {
  accounts?: string[]
  from?: string[]
  from_regex?: string
  subject_any?: string[]
  keywords?: string[]
  folder?: string
  has_attachment?: boolean
}

export interface RuleActions {
  route?: string[]
  drop?: boolean
  tag?: string[]
  stop?: boolean
}

export interface Rule {
  id: string
  name: string
  priority: number
  enabled: boolean
  match: RuleMatch
  actions: RuleActions
}

export interface EventRecord {
  seq: number
  event_id: string
  type: string
  account_id: string
  payload_json: string
  occurred_at: string
}

export interface DeliveryRecord {
  id: number
  event_seq: number
  event_id: string
  target_id: string
  status: string
  attempts: number
  next_attempt_at: string
  last_status_code: number
  last_error: string
  response_snippet: string
  updated_at: string
}

export interface AuditRecord {
  id: number
  token_id: string
  token_name: string
  tool: string
  account_id: string
  args_summary: string
  result_status: string
  error_code: string
  created_at: string
}

export interface DemoWebhookItem {
  received_at: string
  method: string
  headers: Record<string, string>
  body: string
  event_id?: string
  signature_valid?: boolean
}

let csrfToken = ''

export function setCSRFToken(tok: string) {
  csrfToken = tok
}

export function getCSRFToken(): string {
  return csrfToken
}

export async function apiRequest<T>(url: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers || {})
  if (!headers.has('Content-Type') && init.body) {
    headers.set('Content-Type', 'application/json')
  }
  const method = (init.method || 'GET').toUpperCase()
  if (method !== 'GET' && method !== 'HEAD' && csrfToken) {
    headers.set('X-CSRF-Token', csrfToken)
  }
  const resp = await fetch(url, {
    ...init,
    headers,
    credentials: 'same-origin'
  })
  const text = await resp.text()
  let parsed: Record<string, unknown> = {}
  if (text) {
    try {
      parsed = JSON.parse(text) as Record<string, unknown>
    } catch {
      parsed = { error: text }
    }
  }
  if (!resp.ok) {
    const msg = typeof parsed.error === 'string' ? parsed.error : `HTTP ${resp.status}`
    throw new Error(msg)
  }
  return parsed as T
}
