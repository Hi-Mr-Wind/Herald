import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// 构建产物写入 Go 包目录内（go:embed 需要），单二进制分发。
export default defineConfig({
  plugins: [react()],
  base: '/',
  build: {
    outDir: '../internal/api/web',
    emptyOutDir: true,
  },
  server: {
    port: 5173,
    proxy: {
      '/v1': 'http://127.0.0.1:8080',
      '/metrics': 'http://127.0.0.1:8080',
      '/healthz': 'http://127.0.0.1:8080',
    },
  },
});
