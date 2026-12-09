import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// In development the panel talks to a local passifyd and signs in like it
// will in production: with the panel password or the API token.
export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      "/api": {
        target: process.env.PASSIFY_API ?? "http://127.0.0.1:7171",
        // Keep the browser's Host so the daemon's same-origin check passes.
        changeOrigin: false,
        ws: true, // container terminals
      },
    },
  },
});
