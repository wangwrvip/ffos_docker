import { createApp } from 'vue'
import App from './App.vue'
import router from './router'
// 全站主题与布局样式（所有自定义样式集中在本文件，不引用任何外部字体或 CDN 资源）。
import './theme.css'

// 创建 Vue 应用并挂载路由；路由使用 hash 历史，避免依赖服务端路径重写。
createApp(App).use(router).mount('#app')
