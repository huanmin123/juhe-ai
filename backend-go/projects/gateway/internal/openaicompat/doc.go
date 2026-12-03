// Package openaicompat 是 OpenAI 兼容垂直切片的历史包根。2026-11-09 用户
// 裁决网关只做调度与协议转发，不做 RAG / 文件存储 / 向量库，`/v1/files`、
// `/v1/containers`、`/v1/vector_stores` 本地运行时不再装配（非协议 `/v1`
// 路径回落 404）。存储与路由实现 `openaicompatstorage` 已于 2026-12-03 历史
// 技术债清理随零导入死包删除；本包只保留域名记录，不再含实现。
//
// Domain coverage (historical record):
//
//	openai-compatible-files              -> openaicompatstorage files store/routes + file storage（已删除）
//	openai-compatible-vector-stores      -> openaicompatstorage vector-store store/routes + text indexer（已删除）
//	openai-compatible-images             -> openaicompatstorage image generation bridge executor（已删除）
//	openai-compatible-computer           -> 已退役（随 2026-11-07 跨协议桥退役）
//	openai-compatible-code-interpreter   -> 已退役（SEC6：本地 Python 执行器 dead code 删除，见
//	                                         docs/functions/OpenAI托管工具运行时设计.md §1）
//
// 2026-11-07 跨协议 Responses↔Chat 桥退役：openaicompatbridge 域已随桥整体
// 删除；Gemini Code Assist 路径随后续账户退场不再保留原生解包。共享平台侧
// 仍保留 `openaicompatcore` 的协议族常量与 `NormalizeEndpointFamily` 等
// 现役能力，与上述存储面无关。
package openaicompat
