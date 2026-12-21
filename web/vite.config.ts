import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// In development, the browser calls /api/* on the Vite server and Vite
// forwards it to the Go API. That avoids CORS and keeps one origin.
const apiTarget = process.env.API_URL ?? 'http://localhost:8080'

export default defineConfig({
  plugins: [react()],
  server: {
    host: true,
    proxy: {
      '/api': {
        target: apiTarget,
        rewrite: (path) => path.replace(/^\/api/, ''),
      },
    },
  },
})
