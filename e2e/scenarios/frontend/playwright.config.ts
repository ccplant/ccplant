import {defineConfig,devices} from '@playwright/test';
// Live addons sign in through the frontend. A project header would reach the iframe and the JSON report.
const authType = process.env.E2E_PARAM_ADDON_ORIGIN ? undefined : process.env.E2E_AUTH_TYPE;
const authValue = process.env.E2E_AUTH_VALUE || '';
const extraHTTPHeaders: Record<string, string> = authType === 'bearer' ? { Authorization: `Bearer ${authValue}` } : authType === 'api-key' ? { 'X-API-Key': authValue } : {};
export default defineConfig({testDir:'.',timeout:60_000,retries:0,reporter:'json',use:{baseURL:process.env.E2E_TARGET_FRONTEND_URL||'http://localhost:3000',extraHTTPHeaders,trace:'retain-on-failure',screenshot:'only-on-failure'},projects:[{name:'chromium',use:{...devices['Desktop Chrome']}}]})
