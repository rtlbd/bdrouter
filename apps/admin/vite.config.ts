import vue from '@vitejs/plugin-vue';
import { defineConfig, loadEnv } from 'vite';

export default defineConfig(({ mode }) => {
  // The setting comes from the environment or from the .env file in the repository root. That file
  // also holds secrets, so exactly one variable of it is read, and only here: envDir stays this
  // directory, which has no such file, and the pages get no variable at all.
  const name = 'ADMIN_API_PROXY_TARGET';
  const target = loadEnv(mode, '../..', name)[name] || 'http://localhost:8082';

  return {
    plugins: [vue()],
    server: {
      port: 5174,
      strictPort: true,
      // The session cookie and the protection against forged requests need the console and the
      // Admin API on one origin.
      proxy: { '/admin/v1': target },
    },
  };
});
