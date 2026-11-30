package billing

// moonshotModelPricingData — Kimi（Moonshot）K3 系列目录快照，数据源
// catalogdata/moonshot.json（官方人民币价 ÷7.0，platform.kimi.com/docs/
// pricing/chat 2026-11-30 渲染取证）。只收录在售的 kimi-k3.1-pro /
// kimi-k3.1-pro-highspeed / kimi-k3；k2 系列与 moonshot-v1-* 不收录。
var moonshotModelPricingData = mustLoadProviderCatalogModels("moonshot")
