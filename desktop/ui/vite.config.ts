import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// Vite config for the Temporality Desktop UI (React + TypeScript).
// In Tauri dev the app is served on 5173 (see src-tauri/tauri.conf.json devUrl).
export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      // Общая компонентная база клиентов (packages/ui-core).
      "@temporality/ui-core": new URL("../../packages/ui-core/src", import.meta.url).pathname,
    },
  },
  server: {
    port: 5173,
    strictPort: true,
  },
  build: {
    target: "es2022",
    outDir: "dist",
    sourcemap: true,
  },
  clearScreen: false,
});
