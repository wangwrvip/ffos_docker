import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// Vite 构建配置：
// - base: './' 让所有产物资源使用相对路径，适配 ffos 网关的 /apps/<id>/ 子路径；
// - outDir: '../ui' 与 Go 后端托管目录一致（项目根下 ui/）；
// - emptyOutDir: true 每次构建清空旧产物，避免残留旧页面文件。
export default defineConfig({
  base: './',
  plugins: [vue()],
  build: {
    outDir: '../ui',
    emptyOutDir: true,
  },
})
