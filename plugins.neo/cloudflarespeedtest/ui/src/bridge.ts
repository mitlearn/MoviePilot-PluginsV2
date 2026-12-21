export type ThemeMode = 'dark' | 'light'

export interface BridgeError extends Error {
  status?: number
  payload?: any
}

export interface HostMountContext {
  pluginId: string
  trustLevel?: 'official' | 'verified' | 'community'
  proxyBaseUrl: string
  portalRoot?: HTMLElement | null
  theme?: ThemeMode
  getTheme?: () => ThemeMode
  onThemeChange?: (cb: (theme: ThemeMode) => void) => () => void
  fetch: (subPath: string, init?: RequestInit) => Promise<Response>
  signUrl?: (subPath: string) => Promise<string>
  toast?: {
    success: (title: string, description?: string) => void
    error: (title: string, description?: string) => void
    info: (title: string, description?: string) => void
    warning?: (title: string, description?: string) => void
  }
  navigate?: (to: string) => void
}

export interface PluginBridge {
  mode: 'shadow' | 'iframe'
  pluginId: string
  portalRoot: HTMLElement | string
  getTheme: () => ThemeMode
  onThemeChange: (cb: (theme: ThemeMode) => void) => () => void
  fetchJSON: <T = any>(subPath: string, init?: { method?: string; body?: unknown }) => Promise<T>
  toast: (kind: 'success' | 'error' | 'info' | 'warning', msg: string) => void
  navigate: (to: string) => void
}

const BRIDGE_CHANNEL = 'mp-plugin-bridge'
const BRIDGE_VERSION = 1

function makeBridgeError(message: string, status?: number, payload?: any): BridgeError {
  const err = new Error(message) as BridgeError
  err.status = status
  err.payload = payload
  return err
}

export function createShadowBridge(ctx: HostMountContext): PluginBridge {
  let currentTheme: ThemeMode = (ctx.getTheme?.() ?? ctx.theme) === 'light' ? 'light' : 'dark'
  const cleanSub = (p: string) => (p.startsWith('/') ? p : `/${p}`)

  return {
    mode: 'shadow',
    pluginId: ctx.pluginId || 'CloudflareSpeedTest',
    portalRoot: ctx.portalRoot || 'body',
    getTheme: () => currentTheme,
    onThemeChange: cb => {
      if (!ctx.onThemeChange) return () => {}
      return ctx.onThemeChange(t => {
        currentTheme = t === 'light' ? 'light' : 'dark'
        cb(currentTheme)
      })
    },
    async fetchJSON<T = any>(subPath: string, init?: { method?: string; body?: unknown }): Promise<T> {
      const headers: Record<string, string> = {}
      let body: BodyInit | undefined
      if (init?.body !== undefined) {
        headers['Content-Type'] = 'application/json'
        body = JSON.stringify(init.body)
      }
      const res = await ctx.fetch(cleanSub(subPath), {
        method: init?.method || 'GET',
        headers,
        body,
      })
      const payload = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw makeBridgeError(payload?.message || payload?.detail || `HTTP ${res.status}`, res.status, payload)
      }
      return payload as T
    },
    toast: (kind, msg) => {
      const fn = ctx.toast?.[kind] || ctx.toast?.info
      fn?.(msg)
    },
    navigate: to => {
      ctx.navigate?.(to)
    },
  }
}

export function createIframeBridge(pluginId = 'CloudflareSpeedTest'): PluginBridge {
  let reqSeq = 1
  let currentTheme: ThemeMode = 'dark'
  const listeners = new Set<(theme: ThemeMode) => void>()
  const pending = new Map<string, { resolve: (v: any) => void; reject: (e: Error) => void }>()

  window.addEventListener('message', (ev: MessageEvent) => {
    const msg = ev.data
    if (!msg || typeof msg !== 'object' || msg.channel !== BRIDGE_CHANNEL) return
    if (msg.type === 'theme') {
      const nextTheme =
        msg.theme === 'light' || msg.theme === 'dark'
          ? msg.theme
          : msg.colorScheme === 'light' || msg.colorScheme === 'dark'
            ? msg.colorScheme
            : null
      if (nextTheme) {
        currentTheme = nextTheme
        document.documentElement.setAttribute('data-theme', currentTheme)
        document.documentElement.style.colorScheme = currentTheme
        listeners.forEach(fn => fn(currentTheme))
      }
      return
    }
    if (msg.type === 'response' && typeof msg.id === 'string' && pending.has(msg.id)) {
      const slot = pending.get(msg.id)!
      pending.delete(msg.id)
      if (msg.ok) slot.resolve(msg.data)
      else slot.reject(new Error(msg.error || '宿主桥调用失败'))
    }
  })

  const callHost = (method: string, payload?: Record<string, unknown>) =>
    new Promise<any>((resolve, reject) => {
      const id = `req-${Date.now()}-${reqSeq++}`
      pending.set(id, { resolve, reject })
      window.parent.postMessage(
        { channel: BRIDGE_CHANNEL, version: BRIDGE_VERSION, type: 'request', id, method, payload: payload || {} },
        '*',
      )
    })

  window.parent.postMessage({ channel: BRIDGE_CHANNEL, version: BRIDGE_VERSION, type: 'ready' }, '*')

  const cleanSub = (p: string) => (p.startsWith('/') ? p : `/${p}`)

  return {
    mode: 'iframe',
    pluginId,
    portalRoot: 'body',
    getTheme: () => currentTheme,
    onThemeChange: cb => {
      listeners.add(cb)
      return () => listeners.delete(cb)
    },
    async fetchJSON<T = any>(subPath: string, init?: { method?: string; body?: unknown }): Promise<T> {
      const res = await callHost('fetch', {
        path: cleanSub(subPath),
        method: init?.method || 'GET',
        headers: init?.body !== undefined ? { 'Content-Type': 'application/json' } : {},
        body: init?.body !== undefined ? JSON.stringify(init.body) : undefined,
      })
      const text = typeof res?.body === 'string' ? res.body : ''
      let parsed: any = {}
      if (text) {
        try {
          parsed = JSON.parse(text)
        } catch {
          parsed = { raw: text }
        }
      }
      if (!res?.ok || (typeof res?.status === 'number' && res.status >= 400)) {
        throw makeBridgeError(parsed?.message || parsed?.detail || `HTTP ${res?.status ?? 500}`, res?.status, parsed)
      }
      return parsed as T
    },
    toast: (kind, msg) => {
      const text = String(msg || '').trim()
      if (!text) return
      void callHost('toast', { level: kind, title: text }).catch(() => {})
    },
    navigate: to => {
      void callHost('navigate', { to }).catch(() => {})
    },
  }
}

export function observeIframeHeight(rootEl: HTMLElement): () => void {
  let lastHeight = 0
  let rafId = 0
  const flush = () => {
    rafId = 0
    const modalEl = document.querySelector('.neo-modal') as HTMLElement | null
    const modalNeed = modalEl ? Math.min(Math.max(modalEl.scrollHeight, modalEl.getBoundingClientRect().height) + 80, 900) : 0
    const measured = Math.max(rootEl.scrollHeight, rootEl.getBoundingClientRect().height, modalNeed)
    const height = Math.max(360, Math.ceil(measured + 16))
    if (height === lastHeight) return
    lastHeight = height
    window.parent.postMessage({ channel: BRIDGE_CHANNEL, version: BRIDGE_VERSION, type: 'resize', height }, '*')
  }
  const report = () => {
    if (rafId) return
    rafId = window.requestAnimationFrame(flush)
  }
  const ro = new ResizeObserver(report)
  ro.observe(rootEl)
  ro.observe(document.body)
  window.addEventListener('load', report)
  window.addEventListener('resize', report)
  window.addEventListener('orientationchange', report)
  if (document.fonts && document.fonts.ready) {
    void document.fonts.ready.then(report)
  }
  flush()
  return () => {
    if (rafId) window.cancelAnimationFrame(rafId)
    ro.disconnect()
    window.removeEventListener('load', report)
    window.removeEventListener('resize', report)
    window.removeEventListener('orientationchange', report)
  }
}
