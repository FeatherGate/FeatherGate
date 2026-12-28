import { defineConfig, type Connect } from 'vite'
import vue from '@vitejs/plugin-vue'
import { serveBrand } from './brand-assets.mjs'

const brandAssets: Connect.NextHandleFunction = (req, res, next) => {
  const path = req.url?.split('?', 1)[0]
  if (!path || !serveBrand(path, res, true)) next()
}

export default defineConfig({
  plugins: [
    vue(),
    {
      name: 'feathergate-icons',
      configureServer(server) { server.middlewares.use(brandAssets) },
      configurePreviewServer(server) { server.middlewares.use(brandAssets) },
    },
  ],
  build: {
    outDir: 'dist',
    assetsDir: 'assets',
    sourcemap: false,
    target: 'es2022',
  },
})
