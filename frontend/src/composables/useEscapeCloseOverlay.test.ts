import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  dispatchEscapeKeydown,
  findTopmostEscapeOverlay,
  handleEscapeKeydown,
  installEscapeCloseOverlay
} from './useEscapeCloseOverlay'

function appendModal(options: { zIndex?: number; display?: string } = {}): HTMLElement {
  const element = document.createElement('div')
  element.className = 'ant-modal-wrap'
  if (options.zIndex !== undefined) element.style.zIndex = String(options.zIndex)
  if (options.display) element.style.display = options.display
  document.body.append(element)
  return element
}

function appendDrawer(open: boolean): HTMLElement {
  const element = document.createElement('div')
  element.className = open ? 'ant-drawer ant-drawer-open' : 'ant-drawer'
  document.body.append(element)
  return element
}

function escapeEvent(init: KeyboardEventInit = {}): KeyboardEvent {
  return new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true, ...init })
}

afterEach(() => {
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('findTopmostEscapeOverlay', () => {
  it('没有可见弹层时返回 null', () => {
    expect(findTopmostEscapeOverlay()).toBeNull()
  })

  it('忽略 display:none 的弹窗与未打开的抽屉', () => {
    appendModal({ display: 'none' })
    appendDrawer(false)
    expect(findTopmostEscapeOverlay()).toBeNull()
  })

  it('同层级时选择 DOM 顺序靠后的弹窗', () => {
    appendModal({ zIndex: 1000 })
    const later = appendModal({ zIndex: 1000 })
    expect(findTopmostEscapeOverlay()).toBe(later)
  })

  it('优先选择 z-index 更高的弹层', () => {
    const higher = appendModal({ zIndex: 1001 })
    appendModal({ zIndex: 1000 })
    expect(findTopmostEscapeOverlay()).toBe(higher)
  })

  it('识别打开的抽屉', () => {
    appendModal({ display: 'none' })
    const drawer = appendDrawer(true)
    expect(findTopmostEscapeOverlay()).toBe(drawer)
  })
})

describe('dispatchEscapeKeydown', () => {
  it('合成 Esc 事件带 keyCode 27 且不冒泡', () => {
    const overlay = appendModal()
    const documentListener = vi.fn()
    const listener = vi.fn()
    document.addEventListener('keydown', documentListener)
    overlay.addEventListener('keydown', listener)

    dispatchEscapeKeydown(overlay)

    expect(listener).toHaveBeenCalledTimes(1)
    expect(documentListener).not.toHaveBeenCalled()
    const event = listener.mock.calls[0][0] as KeyboardEvent
    expect(event.key).toBe('Escape')
    expect(event.keyCode).toBe(27)
    expect(event.bubbles).toBe(false)
    document.removeEventListener('keydown', documentListener)
  })
})

describe('handleEscapeKeydown', () => {
  it('非 Esc 按键不做处理', () => {
    const overlay = appendModal()
    const listener = vi.fn()
    overlay.addEventListener('keydown', listener)

    expect(handleEscapeKeydown(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))).toBe(false)
    expect(listener).not.toHaveBeenCalled()
  })

  it('输入法组合、已阻止与长按重复的 Esc 不做处理', () => {
    const overlay = appendModal()
    const listener = vi.fn()
    overlay.addEventListener('keydown', listener)

    expect(handleEscapeKeydown(escapeEvent({ isComposing: true }))).toBe(false)
    const prevented = escapeEvent()
    prevented.preventDefault()
    expect(handleEscapeKeydown(prevented)).toBe(false)
    expect(handleEscapeKeydown(escapeEvent({ repeat: true }))).toBe(false)
    expect(listener).not.toHaveBeenCalled()
  })

  it('关闭最上层弹层并返回已处理', () => {
    const lower = appendModal({ zIndex: 1000 })
    const upper = appendModal({ zIndex: 1001 })
    const lowerListener = vi.fn()
    const upperListener = vi.fn()
    lower.addEventListener('keydown', lowerListener)
    upper.addEventListener('keydown', upperListener)

    expect(handleEscapeKeydown(escapeEvent())).toBe(true)
    expect(upperListener).toHaveBeenCalledTimes(1)
    expect(lowerListener).not.toHaveBeenCalled()
  })
})

describe('installEscapeCloseOverlay', () => {
  it('全局监听把 Esc 转交给最上层弹层并可卸载', () => {
    const overlay = appendModal()
    const listener = vi.fn()
    overlay.addEventListener('keydown', listener)

    const remove = installEscapeCloseOverlay()
    document.dispatchEvent(escapeEvent())
    expect(listener).toHaveBeenCalledTimes(1)

    remove()
    document.dispatchEvent(escapeEvent())
    expect(listener).toHaveBeenCalledTimes(1)
  })
})
