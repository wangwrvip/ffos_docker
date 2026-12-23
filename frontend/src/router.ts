import { createRouter, createWebHashHistory } from 'vue-router'

/**
 * 应用路由表：
 * - 使用 hash 历史（createWebHashHistory），托管在任意子路径下都无需服务端额外配置；
 * - 各页面组件按需懒加载，减小首屏体积；
 * - 根路径与未知路径统一重定向到容器列表。
 */
const router = createRouter({
  history: createWebHashHistory(),
  routes: [
    { path: '/', redirect: '/containers' },
    {
      path: '/containers',
      name: 'containers',
      component: () => import('./views/ContainersView.vue'),
    },
    {
      path: '/containers/:id',
      name: 'container-detail',
      component: () => import('./views/ContainerDetailView.vue'),
    },
    {
      path: '/images',
      name: 'images',
      component: () => import('./views/ImagesView.vue'),
    },
    {
      path: '/registry',
      name: 'registry',
      component: () => import('./views/RegistryView.vue'),
    },
    {
      path: '/compose',
      name: 'compose',
      component: () => import('./views/ComposeView.vue'),
    },
    {
      path: '/networks',
      name: 'networks',
      component: () => import('./views/NetworksView.vue'),
    },
    {
      path: '/settings',
      name: 'settings',
      component: () => import('./views/SettingsView.vue'),
    },
    { path: '/:pathMatch(.*)*', redirect: '/containers' },
  ],
})

export default router
