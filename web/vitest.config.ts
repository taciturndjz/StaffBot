import { defineConfig } from "vitest/config";

// 组件交互测试需要 DOM：默认 environment 用 jsdom（纯函数测试也兼容）。
// 不引 @vitejs/plugin-react：tsx 由 esbuild 直接编译（JSX 走 automatic runtime）。
export default defineConfig({
  esbuild: { jsx: "automatic" },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
    globals: false,
  },
});
