import { defineConfig } from 'vite'
import { svelte, vitePreprocess } from '@sveltejs/vite-plugin-svelte'

// Puts the app's own CSS in a cascade layer. Styles outside a layer always win,
// so custom_css from the API works with plain selectors, without !important.
const cssLayer = {
  name: 'css-layer',
  enforce: 'pre',
  transform(code, id) {
    if (/\.css($|\?)/.test(id)) return { code: `@layer app {\n${code}\n}`, map: null }
  },
}

export default defineConfig({
  plugins: [svelte({ preprocess: vitePreprocess() }), cssLayer],
  server: {
    proxy: {
      '/ws': {
        target: 'http://localhost:8080',
        ws: true,
      },
    },
  },
})
