import { writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { defineConfig, type Plugin } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';

// The production build is embedded into the control-plane binary.
const outDir = fileURLToPath(new URL('../control-plane/internal/webui/dist', import.meta.url));

// Keep the tracked placeholder so `go build` works on a fresh checkout.
const keepPlaceholder: Plugin = {
  name: 'keep-dist-placeholder',
  closeBundle() {
    writeFileSync(
      resolve(outDir, '.gitkeep'),
      'Built web client assets are written here by `make webui` (web/ -> vite build).\n',
    );
  },
};

// During `npm run dev`, API calls are proxied to a running control plane.
const apiTarget = process.env.API_URL ?? 'http://localhost:8080';

export default defineConfig({
  plugins: [svelte(), keepPlaceholder],
  build: {
    outDir,
    emptyOutDir: true,
    target: 'es2022',
    sourcemap: false,
  },
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: apiTarget,
        changeOrigin: true,
        ws: true,
        // Session sockets are only accepted from the control plane's own
        // origin, so present that origin for proxied sockets.
        configure: (proxy) => {
          proxy.on('proxyReqWs', (proxyReq) => proxyReq.setHeader('origin', new URL(apiTarget).origin));
        },
      },
    },
  },
});
