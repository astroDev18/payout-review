import path from 'node:path'
import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// The API paths the dev server forwards to the local stack, so the app runs as it will in production.
const apiPaths = ['/cases', '/reviewer', '/ops', '/compliance', '/customers', '/support', '/demo', '/health']

export default defineConfig({
  base: '/app/', // Served by the Go binary at /app/.
  plugins: [react(), tailwindcss()],
  resolve: { alias: { '@': path.resolve(__dirname, 'src') } },
  build: {
    outDir: '../internal/webui/dist',
    emptyOutDir: true,
    // Two pages: the app, and the landing page the Go server answers / with.
    rolldownOptions: { input: { app: path.resolve(__dirname, 'index.html'), landing: path.resolve(__dirname, 'landing.html') } },
  },
  server: {
    port: 5180,
    proxy: Object.fromEntries(apiPaths.map((p) => [p, 'http://127.0.0.1:8090'])),
  },
})
