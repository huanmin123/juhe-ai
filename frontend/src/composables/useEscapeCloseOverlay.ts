import { onBeforeUnmount, onMounted } from 'vue'

// antd 的 Modal / Drawer 只在自己的包裹元素上监听 keydown（vc-dialog 的
// `.ant-modal-wrap`、vc-drawer 的 `.ant-drawer`），ESC 事件必须从弹层内部冒泡
// 才会触发关闭。焦点停留在触发按钮或弹层外时（例如点击工具栏按钮打开弹窗后
// 立刻按 ESC），antd 收不到事件，弹窗无响应。这里在 document 上做一次兜底：
// 把 ESC 转交给最上层可见弹层，由 antd 自己的 keyboard 语义执行关闭，不绕过
// `:keyboard="false"` 和提交中的关闭拦截。
const overlaySelector = '.ant-modal-wrap, .ant-drawer-open'
const escapeKey = 'Escape'
const escapeKeyCode = 27
// antd Modal / Drawer 未显式设置 z-index 时由样式表统一为 1000；同值时按 DOM 顺序判定上层。
const defaultOverlayZIndex = 1000

function isOverlayVisible(element: HTMLElement): boolean {
  return element.style.display !== 'none'
}

function overlayZIndex(element: HTMLElement): number {
  const inlineZIndex = Number.parseInt(element.style.zIndex, 10)
  return Number.isFinite(inlineZIndex) ? inlineZIndex : defaultOverlayZIndex
}

export function findTopmostEscapeOverlay(root: ParentNode = document): HTMLElement | null {
  let topElement: HTMLElement | null = null
  let topZIndex = Number.NEGATIVE_INFINITY
  for (const element of Array.from(root.querySelectorAll<HTMLElement>(overlaySelector))) {
    if (!isOverlayVisible(element)) continue
    const zIndex = overlayZIndex(element)
    // z-index 相同时，DOM 顺序靠后的弹层在视觉上位于上层。
    if (!topElement || zIndex >= topZIndex) {
      topElement = element
      topZIndex = zIndex
    }
  }
  return topElement
}

// 日期 / 时间选择器的下拉面板不单独拦截：antd 选择器响应 Esc 后不阻止冒泡，
// 外层弹窗的 keydown 监听会随之关闭弹窗（antd 既有行为），全局兜底不再重复处理。

export function dispatchEscapeKeydown(element: HTMLElement): void {
  const event = new KeyboardEvent('keydown', {
    key: escapeKey,
    code: 'Escape',
    // 直接派发到弹层包裹元素，由 antd 挂在该元素上的 keydown 监听处理；不冒泡，
    // 避免再次进入 document 上的全局兜底监听。
    bubbles: false,
    cancelable: true
  })
  // vc-dialog / vc-drawer 以 keyCode 27 判定 ESC，KeyboardEventInit 不含该字段。
  Object.defineProperty(event, 'keyCode', { value: escapeKeyCode })
  Object.defineProperty(event, 'which', { value: escapeKeyCode })
  element.dispatchEvent(event)
}

export function handleEscapeKeydown(event: KeyboardEvent): boolean {
  if (event.defaultPrevented || event.repeat || event.isComposing || event.keyCode === 229) return false
  if (event.key !== escapeKey && event.keyCode !== escapeKeyCode) return false
  const overlay = findTopmostEscapeOverlay()
  if (!overlay) return false
  dispatchEscapeKeydown(overlay)
  return true
}

export function installEscapeCloseOverlay(): () => void {
  const listener = (event: KeyboardEvent) => {
    handleEscapeKeydown(event)
  }
  document.addEventListener('keydown', listener)
  return () => document.removeEventListener('keydown', listener)
}

export function useEscapeCloseOverlay(): void {
  let removeListener: (() => void) | undefined
  onMounted(() => {
    removeListener = installEscapeCloseOverlay()
  })
  onBeforeUnmount(() => {
    removeListener?.()
    removeListener = undefined
  })
}
