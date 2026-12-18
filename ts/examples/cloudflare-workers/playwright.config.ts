import { defineConfig } from '@playwright/test'

export default defineConfig({
  testMatch: 'worker.spec.ts',
  use: { browserName: 'chromium' },
  webServer: {
    command: 'npm start -- --port 8797 --inspector-port 0 --var DEMO_TOKEN:example-test',
    url: 'http://127.0.0.1:8797/mcp',
    env: { WRANGLER_SEND_METRICS: 'false' },
  },
})
