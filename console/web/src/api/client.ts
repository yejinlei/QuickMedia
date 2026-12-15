export interface UserInfo {
  id: number
  username: string
  role: string
  created_at?: string
}

export interface NodeItem {
  id: number
  name: string
  endpoint: string
  admin_token?: string
  region: string
  enabled: boolean
  health?: {
    online: boolean
    status: string
    latency_ms: number
    active_paths: number
    viewers: number
    disk_watermark: number
    error?: string
  }
}

export function getToken(): string {
  return localStorage.getItem('qm_console_token') || ''
}

export function setToken(t: string) {
  if (t) localStorage.setItem('qm_console_token', t)
  else localStorage.removeItem('qm_console_token')
}

export async function apiFetch<T = any>(path: string, opts: RequestInit = {}): Promise<T> {
  const headers: Record<string, string> = {
    ...(opts.headers as Record<string, string> || {})
  }
  const tok = getToken()
  if (tok) headers['Authorization'] = `Bearer ${tok}`
  if (opts.body && !headers['Content-Type']) {
    headers['Content-Type'] = 'application/json'
  }
  const res = await fetch(path, { ...opts, headers })
  if (res.status === 401) {
    setToken('')
    throw new Error('登录已过期，请重新登录')
  }
  const text = await res.text()
  let data: any = null
  try { data = text ? JSON.parse(text) : null } catch { data = text }
  if (!res.ok) {
    throw new Error((data && data.error) || `HTTP ${res.status}`)
  }
  return data as T
}

export function nodeProxy<T = any>(nodeId: number, qmPath: string, opts: RequestInit = {}): Promise<T> {
  const clean = qmPath.replace(/^\/+/, '')
  return apiFetch<T>(`/api/nodes/${nodeId}/proxy/${clean}`, opts)
}
