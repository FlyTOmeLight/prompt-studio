import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";

export default defineConfig({
  plugins: [vue()],
  server: {
    proxy: {
      "/v1/": {
        target:
          process.env.PROMPT_STUDIO_API_TARGET || "http://127.0.0.1:18081",
      },
    },
  },
});
