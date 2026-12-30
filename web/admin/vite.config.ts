import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';
import { defineConfig } from 'vitest/config';
import type { Plugin } from 'vite';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const outDir = path.resolve(__dirname, '../../server/internal/adminweb/dist');
const PRESERVED_DOTFILES = new Set(['.gitkeep', '.gitignore']);

function cleanDistPreservingDotfiles(): Plugin {
  return {
    name: 'fairy-clean-dist-preserve-dotfiles',
    apply: 'build',
    buildStart() {
      if (!fs.existsSync(outDir)) {
        fs.mkdirSync(outDir, { recursive: true });
        return;
      }
      for (const entry of fs.readdirSync(outDir)) {
        if (PRESERVED_DOTFILES.has(entry)) {
          continue;
        }
        fs.rmSync(path.join(outDir, entry), { recursive: true, force: true });
      }
    },
  };
}

export default defineConfig({
  base: '/admin/',
  plugins: [react(), tailwindcss(), cleanDistPreservingDotfiles()],
  build: {
    outDir,
    emptyOutDir: false,
    sourcemap: false,
    target: 'es2022',
  },
  server: {
    port: 5173,
    proxy: {
      '/v1': {
        target: 'http://127.0.0.1:18080',
        changeOrigin: false,
      },
    },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: './src/test/setup.ts',
    css: false,
  },
});
