import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

export default defineConfig({
  plugins: [react()],
  // `wails dev` probes 127.0.0.1:5173; Vite's default "localhost" can bind ::1 only.
  server: {
    host: '127.0.0.1',
    port: 5173,
    strictPort: true,
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    // noVNC uses top-level await (ES2022); WebKitGTK 4.1 on the Linux host
    // (2.52+) and current WebView2 / WKWebView all support it.
    target: 'es2022',
  },
})
