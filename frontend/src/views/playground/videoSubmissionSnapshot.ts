// 与 HTTP JSON 请求使用相同的数据语义，解除 Vue 响应式代理后再写入 IndexedDB。
export function videoSubmissionSnapshot<T>(submission: T): T {
  return JSON.parse(JSON.stringify(submission)) as T
}
