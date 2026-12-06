import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  server: {
    // 本机 5173 落在 Windows Hyper-V 保留段（5169-5268），固定 5273。
    port: 5273,
    strictPort: true,
    proxy: {
      // 渠道管理归 im-gateway（8081），其余控制台 API 走 control-plane（8082）。
      "/api/console/v1/channels": { target: "http://127.0.0.1:8081", changeOrigin: true },
      "/api": { target: "http://127.0.0.1:8082", changeOrigin: true },
    },
  },
  build: { rollupOptions: { input: { main: "index.html" } } },
});
