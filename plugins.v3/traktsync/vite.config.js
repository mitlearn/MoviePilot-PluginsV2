import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import federation from '@originjs/vite-plugin-federation'

const stripGlobalVuetifyCss = () => ({
  postcssPlugin: 'strip-global-vuetify-css',
  Once(root) {
    root.walkRules((rule) => {
      const sel = (rule.selector || '').trim()
      if (
        /^(?:html\b|body\b|:root\b|\*\s*(?:$|[,>+~.#[:])|\.v-|\.mdi-|\.rounded(?:\b|-)|\.elevation-\d+\b)/.test(sel)
      ) {
        rule.remove()
      }
    })
  },
})
stripGlobalVuetifyCss.postcss = true

export default defineConfig({
  plugins: [
    vue(),
    federation({
      name: 'TraktSync',
      filename: 'remoteEntry.js',
      exposes: {
        './Config': './src/components/Config.vue',
        './Page': './src/components/Page.vue',
        './AppPage': './src/components/AppPage.vue',
      },
      shared: {
        vue: {
          requiredVersion: false,
          generate: false,
          singleton: true,
        },
        vuetify: {
          requiredVersion: false,
          generate: false,
          singleton: true,
        },
        'vuetify/styles': {
          requiredVersion: false,
          generate: false,
          singleton: true,
        },
      },
    }),
  ],
  css: {
    postcss: {
      plugins: [stripGlobalVuetifyCss()],
    },
  },
  build: {
    target: 'esnext',
    minify: false,
    cssCodeSplit: true,
    rollupOptions: {
      output: {
        format: 'esm',
        entryFileNames: 'assets/[name].js',
        chunkFileNames: 'assets/[name].js',
        assetFileNames: 'assets/[name].[ext]',
      },
    },
  },
})
