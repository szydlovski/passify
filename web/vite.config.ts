import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";

// A stylesheet in the head holds back everything, so on a slow connection the
// page stays blank until it is there. At the end of the body it only holds
// back what follows: the loading screen shows at once, and main.tsx waits for
// the styles before it draws the panel.
const stylesLast: Plugin = {
  name: "styles-last",
  apply: "build",
  transformIndexHtml: {
    order: "post",
    handler(html) {
      const links = html.match(/\s*<link rel="stylesheet"[^>]*>/g) ?? [];
      if (!links.length) throw new Error("index.html has no stylesheet to move");
      return links.reduce((h, l) => h.replace(l, ""), html).replace("</body>", links.map((l) => l.trim()).join("") + "\n  </body>");
    },
  },
};

// In development the panel talks to a local passifyd and signs in like it
// will in production: with the API token.
export default defineConfig({
  plugins: [react(), stylesLast],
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
