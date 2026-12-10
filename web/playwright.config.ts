import { defineConfig } from '@playwright/test'

// The look-and-fix loop: every screen at two widths, against the running local stack.
// Uses the installed Chrome, so no browser download is needed.
export default defineConfig({
  testDir: 'tests',
  outputDir: 'test-results',
  reporter: 'list',
  use: { baseURL: process.env.APP_URL ?? 'http://127.0.0.1:8090', channel: 'chrome' },
  projects: [
    // ASSET_SCALE=2 shoots the desktop screens at retina density, for the landing page's images.
    { name: 'desktop-1440', use: { viewport: { width: 1440, height: 900 }, deviceScaleFactor: Number(process.env.ASSET_SCALE ?? 1) } },
    { name: 'laptop-1024', use: { viewport: { width: 1024, height: 768 } } },
  ],
})
