/**
 * 前端通用格式化辅助函数。
 * 保持纯函数、无副作用，供镜像页与镜像仓库页共用。
 */

/** 字节数格式化为可读单位（KiB/MiB/GiB/TiB）。 */
export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let value = n
  let idx = 0
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024
    idx += 1
  }
  return `${idx === 0 ? value : value.toFixed(2)} ${units[idx]}`
}

/** Unix 秒格式化为本地时间；0 或非法值返回 "-"。 */
export function formatTime(unixSeconds: number): string {
  if (!unixSeconds || unixSeconds <= 0) return '-'
  const d = new Date(unixSeconds * 1000)
  return Number.isNaN(d.getTime()) ? '-' : d.toLocaleString()
}
