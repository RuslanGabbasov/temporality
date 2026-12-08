import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      // Общая компонентная база клиентов (packages/ui-core).
      '@temporality/ui-core': new URL('../packages/ui-core/src', import.meta.url).pathname,
    },
  },
  css: {
    preprocessorOptions: {
      scss: {
        loadPaths: ['node_modules'],
      },
    },
  },
  server: {
    proxy: {
      '/api': {
        target: 'http://localhost:8080',
        changeOrigin: true,
        rewrite: (path: string) => path.replace(/^\/api/, ''),
      },
      '/kernel-api': {
        target: 'http://localhost:8090',
        changeOrigin: true,
        rewrite: (path: string) => path.replace(/^\/kernel-api/, ''),
      },
    },
  },
})