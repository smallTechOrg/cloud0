import { defineConfig, devices } from '@playwright/test';
import { config as loadDotEnv } from 'dotenv';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { E2E_ZER0_ENV, e2eSessionCookie } from './e2e/session';

// Variables come from the repo-root .env (never overriding the process env).
loadDotEnv({ path: path.resolve(import.meta.dirname, '..', '.env'), override: false, quiet: true });

const port = Number(process.env.CLOUD0_E2E_PORT ?? '8097');
const baseURL = `http://127.0.0.1:${port}`;

// Every run gets its own SQLite file so e2e never touches the dev DB
// (globalTeardown removes the directory).
const dbDir = fs.mkdtempSync(path.join(os.tmpdir(), 'cloud0-e2e-'));
process.env.CLOUD0_E2E_DB_DIR = dbDir;
const dbPath = path.join(dbDir, 'cloud0.db');

export default defineConfig({
  testDir: './e2e',
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [['list']],
  timeout: 60_000,
  globalTeardown: './e2e/global-teardown.ts',
  use: {
    baseURL,
    // Signed in through (a stand-in for) Zer0: the only way into cloud0.
    storageState: { cookies: [e2eSessionCookie('127.0.0.1')], origins: [] },
    trace: 'retain-on-failure',
    ...devices['Desktop Chrome'],
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: {
    command: "sh -c './bin/cloud0 migrate up && ./bin/cloud0 serve'",
    cwd: '..',
    url: `${baseURL}/api/v1/health`,
    reuseExistingServer: false,
    timeout: 60_000,
    env: {
      ...process.env,
      CLOUD0_PORT: String(port),
      CLOUD0_DB_PATH: dbPath,
      CLOUD0_PUBLIC_URL: baseURL,
      ...E2E_ZER0_ENV,
      // The journeys assert the original sheet's column order; production
      // deployments choose their own (dynamic when unset). Keep in sync with
      // costtable.SheetColumns / SheetVendors.
      CLOUD0_COST_COLUMNS:
        'Compute Engine; Networking; cloud_sql:CloudSQL=Cloud SQL; Gemini API=Gemini API|Generative Language API; ' +
        'Cloud Run; GCS=Cloud Storage; VM manager=VM Manager; Cloud Build; Cloud Logging; Secret Manager; Artifact Registry',
      CLOUD0_VENDOR_COLUMNS: 'groq:AI Cost (Groq); claude:claude (usage)',
    },
  },
});
