import { createApp } from 'vue'
import App from './App.vue'
import { createShadowBridge, type HostMountContext } from './bridge'
import './style.css'

export function mount(container: HTMLElement, ctx: HostMountContext): () => void {
  const bridge = createShadowBridge(ctx)
  const app = createApp(App, { bridge })
  app.mount(container)
  return () => {
    app.unmount()
  }
}
