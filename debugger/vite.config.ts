import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: [
      // Общая компонентная база клиентов (packages/ui-core).
      {
        find: '@temporality/ui-core',
        replacement: new URL('../packages/ui-core/src', import.meta.url).pathname,
      },
      // React — один экземпляр на бандл: модули packages/ резолвят свои
      // зависимости из packages/ui-core/node_modules, редиректим их на
      // копию приложения (иначе в бандле окажется два React).
      { find: 'react', replacement: new URL('./node_modules/react', import.meta.url).pathname },
      { find: 'react-dom', replacement: new URL('./node_modules/react-dom', import.meta.url).pathname },
      // MDXEditor — один realm для плагинов и компонента. Точное совпадение:
      // подпути (style.css) резолвятся обычным порядком через exports-карту
      // пакета, а не как файл рядом с пакетом.
      {
        find: /^@mdxeditor\/editor$/,
        replacement: new URL('./node_modules/@mdxeditor/editor', import.meta.url).pathname,
      },
    ],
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