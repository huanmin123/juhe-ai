package main

// gatewaychain.go is the G20 AI gateway /v1 chain composition map (Node
// server.ts gateway section + openAIGatewayRouter). Phase 1 gated startup
// behind six unauthored composition adapters; phase 2 authored them. Since
// the 2026-09-21 switch removal, chain assembly is unconditional (the old
// JUHE_AI_GATEWAY_CHAIN_ENABLED gate no longer exists).
//
// The frozen orchestration ports and their composition-root owners:
//
//	gatewaypreauth.RouteResolver          -> chain_routing.go
//	  (gatewayrouting.NormalModelRouteService (G08) projections re-hydrated
//	  through the runtime cache)
//	gatewaydispatch.ProviderDriver        -> chain_driver.go
//	  (gatewayproto/gatewayopenai/gatewayanthropic/gatewaygemini driver surface
//	  + per-protocol upstream URL construction)
//	gatewaypreauth.GatewayAPIKeyValidator -> chain_preflight.go
//	  (models fast-path raw key validation over the runtime cache read)
//	gatewaypreauth.ImagePermissionPreflight -> chain_preflight.go
//	  (request/image-permission-preflight.ts owner)
//	gatewayusage.UsageRecorder durable bridge -> chain_usage.go
//	  (async buffer + file spool; the jobs-module usagewriter takeover point is
//	  registered at spooledUsageRecorder.deliver)
//	gatewaydispatch.AttemptAuditSink      -> chain_usage.go
//	  (attempt audit surface delegated onto the G17 capture)
//	/v1 top-level orchestrator            -> chain_v1.go
//	  (handleOpenAIGatewayRequest: request snapshot -> audit capture -> preauth
//	  -> preflight -> dispatch loop -> response piping -> finalization)
//
// and the concrete runtime collaborators assemble in chain_runtime.go
// (runtime cache G10, G13 circuits/policy/proxy-health, G07 quota services,
// G14 session identity, G11 recoverable wait, Gemini interaction affinity,
// the account/catalog read seams in chain_accounts.go).
//
// Explicitly degraded collaborators (each logs one line on first use, Node
// mirrors the behaviour when the runtime feature is absent):
//
//	gatewaydispatch.SuppressionPort  -> chain_ports.go disabledSuppression
//	gatewaydispatch.DegradationPort  -> chain_ports.go disabledDegradation
//	gatewaydispatch.AccountLocks     -> chain_ports.go disabledAccountLocks
//
// chat (my-chat family): the generation-wave port adapters live in
// chain_chat.go (GenerationExecutor in-process bridge + ModelCatalog /
// ObjectStore / TokenCount, 内部身份通道见 chain_chat_identity.go——免 Key
// 直调后派发鉴权走内部身份通道，无 purpose='chat' API Key), chain_chat_images.go
// (ImageProcessor: x/image decode + built-in lossless VP8L WebP encode) and
// chain_chat_observation.go (ImageObservations). The family mounts together
// with its chat database owner in chain_chat_mount.go — the mount matrix in
// compose.go.
//
// G20 phase-3 additions: the openai-compatible files / vector-stores families
// were mounted on the chain's non-protocol paths until 2026-11-09
// (chain_openaicompat.go, removed 2026-12-04 with the never-assembled compat
// dispatcher; since X01 the legacy bridge proxy is deleted), the
// in-flight quota cost estimator attaches to the pricing catalog
// (chain_pricing.go), and the G14 session identity services wire through
// chain_runtime.go / chain_ports.go.

// gateGatewayChain is the phase-2 gate: every frozen port has an authored
// adapter, so enabling the chain no longer fails. The flag only requires the
// system-api composition (validated in loadRuntimeConfig).
func gateGatewayChain(enabled bool) error {
	_ = enabled
	return nil
}
