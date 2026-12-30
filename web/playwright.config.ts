import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./e2e",
  timeout: 30000,
  workers: 1,
  use: {
    baseURL: process.env.BASE_URL || "http://127.0.0.1:18767",
    viewport: { width: 1400, height: 900 },
    locale: "zh-CN",
    // QA_BROWSER_CHANNEL=chrome runs a spec in real Google Chrome (used by the
    // DO-807 "Chrome 直开" acceptance); unset = bundled Chromium.
    channel: (process.env.QA_BROWSER_CHANNEL as "chrome" | undefined) || undefined,
    launchOptions: {
      // The dev machine has a global HTTP proxy that swallows 127.0.0.1; force
      // Chromium to connect directly so the local runvm http server is reached.
      args: ["--no-proxy-server"],
    },
  },
});
