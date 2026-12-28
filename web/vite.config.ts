import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// In development, the browser calls /api/* on the Vite server and Vite
// forwards it to the Go API. That avoids CORS and keeps one origin.
const apiTarget = process.env.API_URL ?? 'http://localhost:8080'
// Local development convenience only: when DEMO_ADMIN_TOKEN is set, the dev
// proxy adds it to the requests that change something. A production build never has it,
// so the dashboard asks for the token instead.
const demoToken = process.env.DEMO_ADMIN_TOKEN

export default defineConfig({
  plugins: [react()],
  server: {
    host: true,
    proxy: {
      '/api': {
        target: apiTarget,
        rewrite: (path) => path.replace(/^\/api/, ''),
        configure: (proxy) => {
          proxy.on('proxyReq', (req, incoming) => {
            if (demoToken && /^(\/api)?\/v1\/(demo\/|alerts\/test$|incidents\/\d+\/(investigations|close))/.test(incoming.url ?? '') && !req.getHeader('authorization')) {
              req.setHeader('Authorization', `Bearer ${demoToken}`)
            }
          })
        },
      },
    },
  },
})
