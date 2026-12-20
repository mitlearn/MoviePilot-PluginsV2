import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { resolve } from 'node:path'

export default defineConfig(({ mode }) => {
  if (mode === 'iframe') {
    return {
      plugins: [vue()],
      base: './',
      build: {
        outDir: 'dist-iframe',
        emptyOutDir: true,
        rollupOptions: {
          input: resolve(__dirname, 'panel.html'),
        },
      },
    }
  }

  return {
    plugins: [vue()],
    define: {
      'process.env.NODE_ENV': JSON.stringify('production'),
    },
    build: {
      outDir: 'dist',
      emptyOutDir: false,
      lib: {
        entry: resolve(__dirname, 'src/main-shadow.ts'),
        formats: ['es'],
        fileName: () => 'index.mjs',
      },
      rollupOptions: {
        output: {
          assetFileNames: asset => (asset.name?.endsWith('.css') ? 'style.css' : 'assets/[name][extname]'),
        },
      },
    },
  }
})
