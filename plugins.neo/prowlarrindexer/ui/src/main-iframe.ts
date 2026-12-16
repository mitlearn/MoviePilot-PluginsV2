import { createApp } from 'vue'
import App from './App.vue'
import { createIframeBridge, observeIframeHeight } from './bridge'
import './style.css'

const root = document.getElementById('app')!
const bridge = createIframeBridge('ProwlarrIndexer')
const app = createApp(App, { bridge })
app.mount(root)
observeIframeHeight(root)
