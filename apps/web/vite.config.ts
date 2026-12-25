import vue from '@vitejs/plugin-vue';
import { defineConfig } from 'vite';

export default defineConfig({
  plugins: [vue()],
  // Settings come from the environment or from the .env file in the repository root. That file
  // also holds secrets, so the prefix is the full name of the one variable that the browser
  // may see. Never shorten it.
  envDir: '../..',
  envPrefix: 'MANAGEMENT_API_BASE_URL',
  server: { port: 5173, strictPort: true },
});
