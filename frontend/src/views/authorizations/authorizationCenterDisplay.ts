// 授权中心收到 / 发出列表的名称类字段展示（授权发送与领取设计 §6.3）：
// 后端没有名称投影（资源或对象已删除、名称不可得）时显示中文占位，不回退
// 展示裸 ID；授权记录不保存资源名称快照，能取到名称的照常显示。
export function authorizationNameOrPlaceholder(name?: string, id?: string): string {
  if (name) return name
  return id ? '已删除或未知' : '-'
}
