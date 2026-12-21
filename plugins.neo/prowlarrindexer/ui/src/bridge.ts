export type ThemeMode = 'dark' | 'light'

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

export interface IndexerBridge {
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

export function createShadowBridge(ctx: HostMountContext): IndexerBridge {
  let currentTheme: ThemeMode = (ctx.getTheme?.() ?? ctx.theme) === 'light' ? 'light' : 'dark'
  const cleanSub = (p: string) => (p.startsWith('/') ? p : `/${p}`)

  return {
    mode: 'shadow',
    pluginId: ctx.pluginId || 'ProwlarrIndexer',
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
        throw new Error(payload?.message || payload?.detail || `HTTP ${res.status}`)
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

export function createIframeBridge(pluginId = 'ProwlarrIndexer'): IndexerBridge {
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
        throw new Error(parsed?.message || parsed?.detail || `HTTP ${res?.status ?? 500}`)
      }
      return parsed as T
    },
    toast: (kind, msg) => {
      void callHost('toast', { level: kind, title: msg }).catch(() => {})
    },
    navigate: to => {
      void callHost('navigate', { to }).catch(() => {})
    },
  }
}

export function observeIframeHeight(rootEl: HTMLElement): () => void {
  let lastHeight = 0
  const report = () => {
    const modalEl = document.querySelector('.neo-modal') as HTMLElement | null
    const modalHeight = modalEl
      ? Math.max(modalEl.scrollHeight, modalEl.getBoundingClientRect().height) + 64
      : 0
    const measured = Math.max(rootEl.scrollHeight, rootEl.getBoundingClientRect().height, modalHeight)
    const height = Math.max(360, Math.ceil(measured + 16))
    if (height === lastHeight) return
    lastHeight = height
    window.parent.postMessage({ channel: BRIDGE_CHANNEL, version: BRIDGE_VERSION, type: 'resize', height }, '*')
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
  report()
  return () => {
    ro.disconnect()
    window.removeEventListener('load', report)
    window.removeEventListener('resize', report)
    window.removeEventListener('orientationchange', report)
  }
}
