import { defineConfig } from 'vite';
import vue from '@vitejs/plugin-vue';
import federation from '@originjs/vite-plugin-federation';

const GLOBAL_SELECTOR_RE = /^(?:html\b|body\b|:root\b|\*\s*(?:$|[,>+~.#[:])|\.v-|\.mdi-|\.rounded(?:\b|-)|\.elevation-\d+\b)/;

const vuetifyFilterPlugin = () => ({
  postcssPlugin: 'vuetify-filter',
  Once(root) {
    root.walkRules((rule) => {
      const filtered = (rule.selectors || []).filter((selector) => {
        const normalized = selector.replace(/\s+/g, ' ').trim();
        return !GLOBAL_SELECTOR_RE.test(normalized);
      });
      if (filtered.length === 0) {
        rule.remove();
      } else if (filtered.length !== rule.selectors.length) {
        rule.selectors = filtered;
      }
    });
  },
});
vuetifyFilterPlugin.postcss = true;

export default defineConfig({
  plugins: [
    vue(),
    federation({
      name: 'ProwlarrIndexer',
      filename: 'remoteEntry.js',
      exposes: {
        './Config': './src/components/Config.vue',
        './Page': './src/components/Page.vue',
      },
      shared: {
        vue: {
          requiredVersion: '^3.4.0',
          generate: false,
        },
        vuetify: {
          requiredVersion: '^3.6.0',
          generate: false,
        },
      },
    }),
  ],
  css: {
    postcss: {
      plugins: [vuetifyFilterPlugin()],
    },
  },
  build: {
    target: 'esnext',
    minify: false,
    cssCodeSplit: true,
    assetsInlineLimit: 4096,
    rollupOptions: {
      output: {
        minifyInternalExports: false,
      },
    },
  },
});
