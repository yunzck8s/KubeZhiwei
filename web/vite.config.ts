import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { fileURLToPath } from 'node:url'

// 前端最终由 Go 以静态文件方式托管在根路径 / 下（见 web/README.md）。
// dev 阶段通过 proxy 把 /api、/ws 转发到本地后端 :19090。
const BACKEND = process.env.KUBEA_BACKEND || 'http://127.0.0.1:19090'

// https://vite.dev/config/
export default defineConfig({
  base: '/',
  plugins: [react(), tailwindcss()],
  resolve: {
    // shadcn 约定的 @/ 别名（components.json aliases 依赖），仅供 components/ui/** 与 shadcn CLI 使用
    alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) },
  },
  build: {
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (id.includes('node_modules/motion') || id.includes('node_modules/framer-motion')) {
            return 'motion-vendor'
          }
        },
      },
    },
  },
  server: {
    port: 5273,
    proxy: {
      '/api': { target: BACKEND, changeOrigin: true },
      '/ws': { target: BACKEND, changeOrigin: true, ws: true },
    },
  },
})
