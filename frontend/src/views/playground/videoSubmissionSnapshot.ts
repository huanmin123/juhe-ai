// 与 HTTP JSON 请求使用相同的数据语义：以 JSON 深拷贝解除 Vue 响应式代理
// （当前仅用于提交前快照，不落 IndexedDB）。
export function videoSubmissionSnapshot<T>(submission: T): T {
  return JSON.parse(JSON.stringify(submission)) as T
}
