<template>
  <div class="storyboard-prompt-shell">
    <div ref="editor" class="storyboard-prompt-editor" contenteditable="true" role="textbox" aria-label="画面描述" aria-multiline="true" data-placeholder="描述画面，输入 @ 插入参考图、音频或视频" @input="onInput" @paste="onPaste" @keydown="onKeydown" @click="onTokenClick" />
    <div v-if="menuOpen" class="storyboard-prompt-menu" role="listbox" aria-label="选择素材">
      <button v-for="(asset, index) in candidates" :key="asset.id" type="button" :class="{ active: index === activeIndex }" role="option" :aria-selected="index === activeIndex" :disabled="candidateDisabled(asset)" :title="candidateDisabled(asset) ? tokenCapMessage(asset) : asset.label" @mousedown.prevent @click="insertAsset(asset)">
        <img v-if="asset.category !== 'audio' && asset.category !== 'video'" :src="apiUrl(asset.contentUrl)" alt="" />
        <span v-else-if="asset.category === 'video'" class="storyboard-prompt-video-icon" aria-hidden="true">▶</span>
        <span v-else class="storyboard-prompt-audio-icon" aria-hidden="true">♪</span>
        <span>{{ asset.label }}</span>
        <small v-if="asset.category === 'audio'">参考音频</small>
        <small v-else-if="asset.category === 'video'">参考视频</small>
      </button>
      <span v-if="!candidates.length">没有匹配的素材</span>
    </div>
    <Teleport to="body">
      <div v-if="selectedToken" ref="preview" class="storyboard-token-panel" role="group" aria-label="素材预览" :style="previewPosition">
        <strong class="storyboard-token-name" :title="previewName">{{ previewName }}</strong>
        <div class="storyboard-token-preview" :class="{ 'is-video': selectedKind === 'video', 'is-audio': selectedKind === 'audio' }">
          <template v-if="selectedKind === 'image'">
            <img
              v-if="previewUrl"
              :key="previewUrl"
              :src="previewUrl"
              :alt="previewName"
              :class="{ 'is-loaded': previewImageState === 'ready' }"
              @load="previewImageState = 'ready'"
              @error="previewImageState = 'failed'"
            />
            <span v-if="!previewUrl || previewImageState === 'failed'" role="status">图片暂不可预览</span>
            <span v-else-if="previewImageState === 'loading'" role="status">图片加载中…</span>
          </template>
          <audio v-else-if="selectedKind === 'audio' && previewUrl" :src="previewUrl" controls preload="metadata" :aria-label="`试听 ${previewName}`" />
          <video v-else-if="selectedKind === 'video' && previewUrl" :src="previewUrl" controls preload="metadata" :aria-label="`预览 ${previewName}`" />
          <span v-else role="status">素材不可用</span>
        </div>
      </div>
    </Teleport>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import type { CSSProperties } from 'vue'
import { apiUrl } from '@/api/http'
import type { PlaygroundVideoAsset, PlaygroundVideoPromptPart } from '@/types/domain/playground'

type TokenCategory = 'image' | 'audio' | 'video'

const props = defineProps<{
  modelValue: PlaygroundVideoPromptPart[]
  assets: PlaygroundVideoAsset[]
  maxReferenceImages?: number
  maxReferenceAudios?: number
  maxReferenceVideos?: number
}>()
const emit = defineEmits<{ 'update:modelValue': [value: PlaygroundVideoPromptPart[]] }>()
const editor = ref<HTMLElement>()
defineExpose({ focus: () => editor.value?.focus() })
const menuOpen = ref(false)
const query = ref('')
const activeIndex = ref(0)
const selectedToken = ref<HTMLElement>()
const preview = ref<HTMLElement>()
const previewPosition = ref<CSSProperties>()
const previewImageState = ref<'loading' | 'ready' | 'failed'>('loading')
const allAssets = computed(() => props.assets)
const imageLimit = computed(() => positiveLimit(props.maxReferenceImages))
// 未拿到型号元数据时按产品上限 3 条兜底；型号明确给出 0 表示不支持该类引用，不能兜底成可插入。
const audioLimit = computed(() => props.maxReferenceAudios === undefined ? 3 : Math.max(0, props.maxReferenceAudios))
const videoLimit = computed(() => props.maxReferenceVideos === undefined ? 3 : Math.max(0, props.maxReferenceVideos))

const selectedKind = computed<TokenCategory | undefined>(() => selectedToken.value?.dataset.kind as TokenCategory | undefined)
const selectedAsset = computed(() => selectedKind.value ? allAssets.value.find((asset) => asset.id === selectedToken.value?.dataset.ref) : undefined)
const previewName = computed(() => selectedAsset.value?.label ?? (selectedKind.value === 'video' ? '参考视频不可用' : '素材不可用'))
const previewUrl = computed(() => {
  if (!selectedKind.value) return ''
  if (selectedKind.value === 'video') return selectedAsset.value?.contentUrl || selectedToken.value?.dataset.ref || ''
  return selectedAsset.value?.contentUrl ? apiUrl(selectedAsset.value.contentUrl) : ''
})
watch(previewUrl, () => { previewImageState.value = 'loading' }, { flush: 'sync' })

const candidates = computed(() => allAssets.value.filter((asset) => asset.label.toLocaleLowerCase().includes(query.value.toLocaleLowerCase())))
let candidateRange: Range | undefined
let internalUpdate = false

function positiveLimit(value?: number): number { return value && value > 0 ? value : 0 }
function assetCategory(id: string): TokenCategory {
  const category = allAssets.value.find((asset) => asset.id === id)?.category
  return category === 'audio' ? 'audio' : category === 'video' ? 'video' : 'image'
}
function assetURL(id: string): string { return allAssets.value.find((asset) => asset.id === id && asset.category === 'video')?.contentUrl || '' }
function tokenName(category: TokenCategory, number: number): string { return `@${category === 'image' ? 'Image' : category === 'audio' ? 'Audio' : 'Video'}${number}` }
function refOf(part: PlaygroundVideoPromptPart): string { return part.type === 'asset' ? part.assetId : part.type === 'video_url' ? part.url : '' }
// 视频按出站 URL 编号，与后端去重口径一致；图片/音频按素材 ID。
function tokenKey(category: TokenCategory, ref: string): string {
  return category === 'video' ? `video:${assetURL(ref) || ref}` : `${category}:${ref}`
}

// Number each family from 1 in first-appearance order. Reusing the same
// asset/URL keeps its number, matching the backend compiler.
function partNumber(ref: string, category: TokenCategory): number {
  const numbers = new Map<string, number>()
  const counters: Record<TokenCategory, number> = { image: 0, audio: 0, video: 0 }
  for (const part of props.modelValue) {
    if (part.type === 'text') continue
    const kind = part.type === 'asset' ? assetCategory(part.assetId) : 'video' as const
    const key = tokenKey(kind, refOf(part))
    if (!numbers.has(key)) numbers.set(key, ++counters[kind])
  }
  return numbers.get(tokenKey(category, ref)) || 0
}
function uniqueReferenceCount(category: TokenCategory): number {
  const seen = new Set<string>()
  for (const part of props.modelValue) {
    if (part.type === 'text') continue
    const kind = part.type === 'asset' ? assetCategory(part.assetId) : 'video' as const
    if (kind === category) seen.add(tokenKey(kind, refOf(part)))
  }
  return seen.size
}
function hasAsset(assetId: string): boolean {
  return props.modelValue.some((part) => part.type === 'asset' && part.assetId === assetId)
}
function candidateDisabled(asset: PlaygroundVideoAsset): boolean {
  const category: TokenCategory = asset.category === 'audio' ? 'audio' : asset.category === 'video' ? 'video' : 'image'
  if (category === 'audio') {
    if (audioLimit.value <= 0) return true
    return uniqueReferenceCount('audio') >= audioLimit.value && !hasAsset(asset.id)
  }
  if (category === 'video') {
    if (videoLimit.value <= 0) return true
    return uniqueReferenceCount('video') >= videoLimit.value && !hasAsset(asset.id)
  }
  if (!imageLimit.value) return false
  return uniqueReferenceCount('image') >= imageLimit.value && !hasAsset(asset.id)
}
function tokenCapMessage(asset: PlaygroundVideoAsset): string {
  if (asset.category === 'video') return videoLimit.value <= 0 ? '当前型号不支持参考视频' : `参考视频最多 ${videoLimit.value} 条`
  if (asset.category === 'audio') return audioLimit.value <= 0 ? '当前型号不支持参考音频' : `参考音频最多 ${audioLimit.value} 条`
  return `参考图最多 ${imageLimit.value} 张`
}

function token(category: TokenCategory, ref: string, isAsset = true): HTMLElement {
  const node = document.createElement('span')
  node.className = `storyboard-prompt-token token-${category}`
  node.dataset.kind = category
  node.dataset.ref = ref
  if (isAsset) node.dataset.asset = '1'
  node.contentEditable = 'false'
  node.tabIndex = 0
  node.setAttribute('role', 'button')
  node.setAttribute('aria-expanded', 'false')
  updateTokenLabel(node)
  return node
}
function videoURLLabel(url: string): string {
  try { return new URL(url).hostname || '参考视频' } catch { return '参考视频' }
}
function tokenIcon(category: TokenCategory): string { return category === 'audio' ? '♪' : category === 'video' ? '▶' : '▦' }
// 编辑区以缩略图/图标加素材名称呈现引用，编号只在编译发送时生成；
// 悬停标题与无障碍标签保留 @ImageN，便于核对但不占正文视觉。
function updateTokenLabel(node: HTMLElement, number?: number): void {
  const category = (node.dataset.kind || 'image') as TokenCategory
  const ref = node.dataset.ref || ''
  const isAsset = node.dataset.asset === '1'
  const asset = isAsset ? allAssets.value.find((item) => item.id === ref) : undefined
  const label = isAsset ? (asset?.label || '素材不可用') : videoURLLabel(ref)
  const resolved = number ?? partNumber(ref, category)
  const name = resolved ? tokenName(category, resolved) : ''
  node.setAttribute('aria-label', name ? `${label}（${name}）` : label)
  node.title = name ? `${name} · ${isAsset ? label : ref}` : (isAsset ? label : ref)
  const imageURL = category === 'image' && isAsset && asset?.contentUrl ? apiUrl(asset.contentUrl) : ''
  const signature = `${category}|${imageURL}|${label}`
  if (node.dataset.signature === signature) return
  node.dataset.signature = signature
  const children: Node[] = []
  if (imageURL) {
    const image = document.createElement('img')
    image.src = imageURL
    image.alt = ''
    image.draggable = false
    children.push(image)
  } else {
    const icon = document.createElement('span')
    icon.className = 'storyboard-prompt-token-icon'
    icon.setAttribute('aria-hidden', 'true')
    icon.textContent = tokenIcon(category)
    children.push(icon)
  }
  const caption = document.createElement('span')
  caption.className = 'storyboard-prompt-token-label'
  caption.textContent = label
  children.push(caption)
  node.replaceChildren(...children)
}
function render(): void {
  if (!editor.value) return
  closePreview()
  editor.value.replaceChildren(...props.modelValue.map((part) => part.type === 'text' ? document.createTextNode(part.text) : part.type === 'asset' ? token(assetCategory(part.assetId), part.assetId, true) : token('video', part.url, false)))
}
onMounted(render)
watch(() => props.modelValue, () => { if (!internalUpdate) void nextTick(render); internalUpdate = false }, { deep: true })
watch(allAssets, () => {
  editor.value?.querySelectorAll<HTMLElement>('.storyboard-prompt-token').forEach(updateTokenLabel)
}, { deep: true })

function readParts(): PlaygroundVideoPromptPart[] {
  const parts: PlaygroundVideoPromptPart[] = []
  let text = ''
  const flush = (): void => { if (text) parts.push({ type: 'text', text }); text = '' }
  const visit = (node: Node): void => {
    if (node.nodeType === Node.TEXT_NODE) { text += node.textContent || ''; return }
    if (node.nodeType !== Node.ELEMENT_NODE) return
    const element = node as HTMLElement
    if (element.dataset.ref && element.classList.contains('storyboard-prompt-token')) {
      flush()
      if (element.dataset.kind === 'video' && element.dataset.asset !== '1') parts.push({ type: 'video_url', url: element.dataset.ref })
      else parts.push({ type: 'asset', assetId: element.dataset.ref })
      return
    }
    if (element.tagName === 'BR') { text += '\n'; return }
    for (const child of Array.from(element.childNodes)) visit(child)
    if (element !== editor.value && (element.tagName === 'DIV' || element.tagName === 'P')) text += '\n'
  }
  for (const child of Array.from(editor.value?.childNodes || [])) visit(child)
  flush()
  return parts.length ? parts : [{ type: 'text', text: '' }]
}
function publish(): void { internalUpdate = true; emit('update:modelValue', readParts()) }
function renumber(): void {
  const counters: Record<TokenCategory, number> = { image: 0, audio: 0, video: 0 }
  const numbers = new Map<string, number>()
  editor.value?.querySelectorAll<HTMLElement>('.storyboard-prompt-token').forEach((node) => {
    const category = (node.dataset.kind || 'image') as TokenCategory
    const ref = node.dataset.ref || ''
    const key = tokenKey(category, ref)
    let number = numbers.get(key)
    if (!number) { number = ++counters[category]; numbers.set(key, number) }
    updateTokenLabel(node, number)
  })
}
function onInput(): void { closePreview(); renumber(); publish(); updateMenu() }
function updateMenu(): void {
  const selection = window.getSelection()
  const node = selection?.anchorNode
  if (!editor.value || !selection?.rangeCount || !node || node.nodeType !== Node.TEXT_NODE || !editor.value.contains(node)) { menuOpen.value = false; candidateRange = undefined; return }
  const offset = selection.anchorOffset
  const match = /@([^\s@]*)$/.exec(node.textContent?.slice(0, offset) || '')
  if (!match) { menuOpen.value = false; candidateRange = undefined; return }
  candidateRange = document.createRange()
  candidateRange.setStart(node, offset - match[0].length)
  candidateRange.setEnd(node, offset)
  query.value = match[1]
  activeIndex.value = 0
  menuOpen.value = true
}
function insertAsset(asset: PlaygroundVideoAsset): void {
  if (candidateDisabled(asset)) return
  if (!candidateRange || !editor.value?.contains(candidateRange.startContainer)) return
  const range = candidateRange.cloneRange()
  range.deleteContents()
  const kind: TokenCategory = asset.category === 'audio' ? 'audio' : asset.category === 'video' ? 'video' : 'image'
  const node = token(kind, asset.id)
  const spacer = document.createTextNode(' ')
  range.insertNode(spacer); range.insertNode(node)
  range.setStartAfter(spacer); range.collapse(true)
  editor.value.focus()
  const selection = window.getSelection(); selection?.removeAllRanges(); selection?.addRange(range)
  menuOpen.value = false; candidateRange = undefined; renumber(); publish()
}
function onPaste(event: ClipboardEvent): void {
  event.preventDefault()
  const selection = window.getSelection()
  if (!editor.value || !selection?.rangeCount || !editor.value.contains(selection.anchorNode)) return
  const range = selection.getRangeAt(0); range.deleteContents()
  const node = document.createTextNode(event.clipboardData?.getData('text/plain') || '')
  range.insertNode(node); range.setStartAfter(node); range.collapse(true); selection.removeAllRanges(); selection.addRange(range)
  onInput()
}
function onKeydown(event: KeyboardEvent): void {
  const target = event.target as HTMLElement
  const tokenNode = target.closest<HTMLElement>('.storyboard-prompt-token')
  if (tokenNode && (event.key === 'Enter' || event.key === ' ')) { event.preventDefault(); selectToken(tokenNode); return }
  if (!menuOpen.value && event.key === 'Enter' && !event.isComposing) {
    event.preventDefault()
    const selection = window.getSelection()
    if (!editor.value || !selection?.rangeCount || !editor.value.contains(selection.anchorNode)) return
    const range = selection.getRangeAt(0); range.deleteContents()
    const newline = document.createTextNode('\n'); range.insertNode(newline); range.setStartAfter(newline); range.collapse(true)
    selection.removeAllRanges(); selection.addRange(range); publish(); return
  }
  if (!menuOpen.value) return
  if (event.key === 'Escape') { event.preventDefault(); menuOpen.value = false }
  else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') { event.preventDefault(); const length = candidates.value.length; if (length) activeIndex.value = (activeIndex.value + (event.key === 'ArrowDown' ? 1 : -1) + length) % length }
  else if (event.key === 'Enter' && candidates.value[activeIndex.value] && !candidateDisabled(candidates.value[activeIndex.value])) { event.preventDefault(); insertAsset(candidates.value[activeIndex.value]) }
}
function onTokenClick(event: MouseEvent): void {
  const target = event.target as HTMLElement
  const tokenNode = target.closest<HTMLElement>('.storyboard-prompt-token')
  if (tokenNode && editor.value?.contains(tokenNode)) selectToken(tokenNode)
}
function selectToken(target: HTMLElement): void {
  if (selectedToken.value === target) {
    closePreview()
    return
  }
  const anchor = target.getBoundingClientRect()
  const margin = 8
  const gap = 8
  const category = target.dataset.kind
  const height = category === 'audio' ? 112 : 198
  const viewport = document.documentElement
  const width = Math.min(236, viewport.clientWidth - margin * 2)
  const center = anchor.left + anchor.width / 2
  const left = Math.max(margin, Math.min(center - width / 2, viewport.clientWidth - width - margin))
  const above = anchor.top >= height + margin + gap
  previewPosition.value = {
    left: `${left}px`,
    width: `${width}px`,
    height: `${height}px`,
    top: `${above ? anchor.top - gap - height : Math.max(margin, Math.min(anchor.bottom + gap, viewport.clientHeight - height - margin))}px`,
  }
  menuOpen.value = false
  selectedToken.value?.setAttribute('aria-expanded', 'false')
  if (!selectedToken.value) previewImageState.value = 'loading'
  selectedToken.value = target
  target.setAttribute('aria-expanded', 'true')
}
function closePreview(): void {
  selectedToken.value?.setAttribute('aria-expanded', 'false')
  selectedToken.value = undefined
}
watch(selectedToken, (target, _, onCleanup) => {
  if (!target) return
  const dismissOutside = (event: PointerEvent): void => {
    if (!(event.target instanceof Node)) return
    if (!target.contains(event.target) && !preview.value?.contains(event.target)) closePreview()
  }
  const dismissOnEscape = (event: KeyboardEvent): void => {
    if (event.key !== 'Escape') return
    event.stopPropagation()
    event.preventDefault()
    closePreview()
  }
  document.addEventListener('pointerdown', dismissOutside, true)
  document.addEventListener('keydown', dismissOnEscape, true)
  document.addEventListener('scroll', closePreview, true)
  window.addEventListener('resize', closePreview)
  onCleanup(() => {
    document.removeEventListener('pointerdown', dismissOutside, true)
    document.removeEventListener('keydown', dismissOnEscape, true)
    document.removeEventListener('scroll', closePreview, true)
    window.removeEventListener('resize', closePreview)
  })
})
</script>

<style scoped>
.storyboard-prompt-shell{position:relative}.storyboard-prompt-editor{min-height:110px;padding:9px 11px;border:1px solid var(--juhe-border);border-radius:6px;white-space:pre-wrap;overflow-wrap:anywhere;outline:none}.storyboard-prompt-editor:focus{border-color:var(--juhe-accent)}.storyboard-prompt-editor:empty::before{content:attr(data-placeholder);color:var(--juhe-faint);pointer-events:none}.storyboard-prompt-editor :deep(.storyboard-prompt-token){display:inline-flex;max-width:200px;align-items:center;gap:4px;margin:0 2px;padding:1px 6px 1px 3px;border-radius:4px;background:var(--juhe-accent-soft);color:var(--juhe-accent);cursor:pointer;line-height:1.5;vertical-align:middle}.storyboard-prompt-editor :deep(.storyboard-prompt-token img){width:18px;height:18px;flex:none;border-radius:3px;object-fit:cover}.storyboard-prompt-editor :deep(.storyboard-prompt-token-icon){display:grid;width:18px;height:18px;flex:none;place-items:center;border-radius:3px;background:color-mix(in srgb, var(--juhe-fg) 6%, transparent);font-size:11px;line-height:1}.storyboard-prompt-editor :deep(.storyboard-prompt-token-label){overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.storyboard-prompt-editor :deep(.storyboard-prompt-token.token-audio){background:var(--juhe-warn-soft);color:var(--juhe-warn)}.storyboard-prompt-editor :deep(.storyboard-prompt-token.token-video){background:var(--juhe-violet-soft);color:var(--juhe-violet)}.storyboard-prompt-editor :deep(.storyboard-prompt-token:focus-visible){outline:2px solid var(--juhe-accent)}.storyboard-prompt-menu{position:absolute;z-index:5;top:100%;left:0;right:0;max-height:220px;overflow:auto;padding:4px;background:var(--juhe-surface);border:1px solid var(--juhe-border);border-radius:6px;box-shadow:var(--juhe-shadow-raised)}.storyboard-prompt-menu button{display:flex;width:100%;align-items:center;gap:8px;padding:6px;border:0;background:transparent;text-align:left;cursor:pointer}.storyboard-prompt-menu button:hover,.storyboard-prompt-menu button.active{background:var(--juhe-hover)}.storyboard-prompt-menu button:disabled{cursor:not-allowed;opacity:.5}.storyboard-prompt-menu img{width:28px;height:28px;object-fit:cover;border-radius:3px}.storyboard-prompt-menu small{margin-left:auto;color:var(--juhe-muted)}.storyboard-prompt-audio-icon{display:grid;width:28px;height:28px;place-items:center;border-radius:3px;background:var(--juhe-warn-soft);color:var(--juhe-warn)}.storyboard-prompt-video-icon{display:grid;width:28px;height:28px;place-items:center;border-radius:3px;background:var(--juhe-violet-soft);color:var(--juhe-violet);font-size:12px}
.storyboard-token-panel {
  position: fixed;
  z-index: 1050;
  box-sizing: border-box;
  display: grid;
  grid-template-rows: 20px 1fr;
  gap: 8px;
  padding: 10px;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
  background: var(--juhe-surface);
  box-shadow: var(--juhe-shadow-raised);
}
.storyboard-token-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  line-height: 20px;
}
.storyboard-token-preview {
  position: relative;
  display: grid;
  place-items: center;
  overflow: hidden;
  border-radius: 5px;
  background: var(--juhe-surface-soft);
  color: var(--juhe-muted);
  font-size: 12px;
}
.storyboard-token-preview img {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: contain;
  visibility: hidden;
}
.storyboard-token-preview img.is-loaded {
  visibility: visible;
}
.storyboard-token-preview audio {
  width: 100%;
}
.storyboard-token-preview video {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: contain;
}
</style>
