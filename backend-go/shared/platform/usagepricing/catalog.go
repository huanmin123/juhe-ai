package usagepricing

// catalog.go：usagewriter 定价冻结的目录适配器。
//
// 数据源是业务库 models 单表（builtin/global 行；个人价格作用域随 2026-11-26
// 目标退役）。适配器只负责读取目录行并调用唯一四级 resolver（resolver.go），
// 不再保留第二套匹配/计费实现：计费引擎在 usagepricing/billing，候选顺序在
// Resolver。
//
// 读取面刻意包含 disabled/draft 行，供 resolver 产出 row_disabled/row_draft
// 诊断；catalog_visible 与 shutdown_date 不参与计价候选过滤（目标 §4.2）。
//
// 缓存：gateway/jobs 只读镜像收不到写路径失效事件，用 60s 短 TTL 替代；
// 读取失败负缓存 10s，且返回 error 由调用方标 catalog_error，不静默复用
// 陈旧数据。

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/mediapricing"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

const (
	usagePricingCatalogCacheTTL      = 60 * time.Second
	usagePricingCatalogErrorTTL      = 10 * time.Second
	usagePricingCatalogLoadTimeout   = 5 * time.Second
	usagePricingCatalogCacheMaxEntry = 1
)

// usagePricingCatalog 实现 usagewriter.CatalogPricing（组合根侧适配器）。
type usagePricingCatalog struct {
	db  *sql.DB
	now func() time.Time

	mu     sync.Mutex
	entry  usagePricingCatalogEntry
	loaded bool
}

type usagePricingCatalogEntry struct {
	rows      []CatalogPriceRow
	expiresAt time.Time
	err       error
}

func NewCatalog(db *sql.DB) *usagePricingCatalog {
	return &usagePricingCatalog{db: db, now: time.Now}
}

// ResolvePricing 是 usagewriter.CatalogPricing 的唯一入口：读目录 → 四级
// resolver → 计费快照。目录读取失败返回 catalog_error（catalog_read_failed），
// 调用方仍落使用记录。
func (c *usagePricingCatalog) ResolvePricing(ctx context.Context, providerCode string, systemAccountID string, upstreamModel string, requestedModel string, serviceTier string, input usagewriter.UsageRecordInput) usagewriter.PricingFacts {
	facts := usagewriter.PricingFacts{}
	rows, err := c.lookup(ctx)
	if err != nil {
		facts.PricingStatus = PricingStatusCatalogError
		facts.PricingStatusReason = PricingStatusReasonCatalogReadFailed
		return facts
	}
	model := strings.TrimSpace(upstreamModel)
	if model == "" {
		model = strings.TrimSpace(requestedModel)
	}
	resolution := ResolvePrice(rows, PriceQuery{
		UpstreamModel: model,
		ProviderCode:  providerCode,
		ServiceTier:   serviceTier,
		Usage:         priceUsageFromWriterInput(input),
	})
	facts.PricingModel = resolution.PricingModel
	facts.PricingStatus = resolution.Status
	facts.PricingStatusReason = resolution.Reason
	if resolution.Breakdown != nil {
		snapshot := writerBreakdownFromBilling(resolution.Breakdown)
		snapshot.PricingStatus = resolution.Status
		snapshot.PricingStatusReason = resolution.Reason
		facts.Breakdown = snapshot
	}
	return facts
}

// lookup 返回跨 vendor 的平台目录（builtin/global）短缓存。目录查询必须有界：
// 调用方可能传 context.Background()，PG 黑洞时不能让冻结路径无限挂起。
func (c *usagePricingCatalog) lookup(ctx context.Context) ([]CatalogPriceRow, error) {
	if c == nil || c.db == nil {
		return nil, errCatalogUnavailable
	}
	now := c.now()
	c.mu.Lock()
	if c.loaded && now.Before(c.entry.expiresAt) {
		entry := c.entry
		c.mu.Unlock()
		return entry.rows, entry.err
	}
	c.mu.Unlock()

	loadCtx, cancel := context.WithTimeout(ctx, usagePricingCatalogLoadTimeout)
	rows, err := c.load(loadCtx)
	cancel()
	entry := usagePricingCatalogEntry{rows: rows, err: err, expiresAt: now.Add(usagePricingCatalogCacheTTL)}
	if err != nil {
		entry.expiresAt = now.Add(usagePricingCatalogErrorTTL)
	}
	c.mu.Lock()
	c.entry = entry
	c.loaded = true
	c.mu.Unlock()
	return entry.rows, entry.err
}

var errCatalogUnavailable = &catalogUnavailableError{}

type catalogUnavailableError struct{}

func (*catalogUnavailableError) Error() string { return "usage pricing catalog unavailable" }

func (c *usagePricingCatalog) table(name string) string {
	return "juhe_business." + name
}

func (c *usagePricingCatalog) bind(query string) string {
	var out strings.Builder
	index := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			out.WriteString("$" + strconv.Itoa(index))
			index++
			continue
		}
		out.WriteByte(query[i])
	}
	return out.String()
}

// usageCatalogPricingColumns 是 models 单表的计价读取列。upstream_model 是
// 计价身份；public_model 只作展示；status/release_date/catalog_order 供
// resolver 判定与品牌级日期选择。
var usageCatalogPricingColumns = strings.Join([]string{
	"vendor_code", "scope", "public_model", "upstream_model", "status",
	"release_date", "catalog_order", "supported_endpoint_modes_json",
	"supported_service_tiers_json", "service_tier_prices_json",
	"input_usd_per_1m", "output_usd_per_1m", "cached_input_usd_per_1m",
	"cache_write_usd_per_1m", "cache_write_1h_usd_per_1m", "cache_storage_usd_per_1m_per_hour",
	"image_input_usd_per_1m", "image_output_usd_per_1m",
	"audio_input_usd_per_1m", "audio_output_usd_per_1m", "output_usd_per_image",
	"media_pricing_json",
	"long_context_input_token_threshold", "long_context_input_token_threshold_inclusive",
	"long_context_input_cost_multiplier", "long_context_output_cost_multiplier",
}, ", ")

func (c *usagePricingCatalog) load(ctx context.Context) ([]CatalogPriceRow, error) {
	query := c.bind(`SELECT ` + usageCatalogPricingColumns + ` FROM ` + c.table("models") + `
		WHERE scope IN ('builtin', 'global')
		ORDER BY vendor_code, catalog_order, upstream_model, id`)
	rows, err := c.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CatalogPriceRow, 0, 256)
	for rows.Next() {
		row, ok, err := scanUsageCatalogPricingRow(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, row)
		}
	}
	return out, rows.Err()
}

func scanUsageCatalogPricingRow(rows *sql.Rows) (CatalogPriceRow, bool, error) {
	var (
		vendorCode        sql.NullString
		scope             sql.NullString
		publicModel       sql.NullString
		upstreamModel     sql.NullString
		status            sql.NullString
		releaseDate       sql.NullString
		catalogOrder      sql.NullInt64
		endpointModesJSON sql.NullString
		supportedTiers    sql.NullString
		tierPricesJSON    sql.NullString
		mediaPricingJSON  sql.NullString
		longContext       usageCatalogLongContextScan
		values            [11]sql.NullFloat64
	)
	dest := []any{
		&vendorCode, &scope, &publicModel, &upstreamModel, &status,
		&releaseDate, &catalogOrder, &endpointModesJSON,
		&supportedTiers, &tierPricesJSON,
		&values[0], &values[1], &values[2], &values[3], &values[4], &values[5],
		&values[6], &values[7], &values[8], &values[9], &values[10],
		&mediaPricingJSON,
		&longContext.threshold, &longContext.thresholdInclusive,
		&longContext.inputMultiplier, &longContext.outputMultiplier,
	}
	if err := rows.Scan(dest...); err != nil {
		return CatalogPriceRow{}, false, err
	}
	upstream := strings.TrimSpace(upstreamModel.String)
	if upstream == "" {
		// 空名历史行不参与计价（迁移差异清单负责处置），不静默编造名字。
		return CatalogPriceRow{}, false, nil
	}
	pricing := billing.Pricing{
		ProviderCode: strings.TrimSpace(vendorCode.String),
		Model:        upstream,
		Mode:         usageCatalogModeFromEndpointModes(endpointModesJSON.String),
		PriceSet: billing.PriceSet{
			InputUsdPer1M:               nullFloatPtr(values[0]),
			OutputUsdPer1M:              nullFloatPtr(values[1]),
			CachedInputUsdPer1M:         nullFloatPtr(values[2]),
			CacheWriteUsdPer1M:          nullFloatPtr(values[3]),
			CacheWrite1hUsdPer1M:        nullFloatPtr(values[4]),
			CacheStorageUsdPer1MPerHour: nullFloatPtr(values[5]),
			ImageInputUsdPer1M:          nullFloatPtr(values[6]),
			ImageOutputUsdPer1M:         nullFloatPtr(values[7]),
			AudioInputUsdPer1M:          nullFloatPtr(values[8]),
			AudioOutputUsdPer1M:         nullFloatPtr(values[9]),
			OutputUsdPerImage:           nullFloatPtr(values[10]),
		},
		SupportedServiceTiers: decodeUsageCatalogStringList(supportedTiers),
		ServiceTierPrices:     decodeUsageCatalogTierPrices(tierPricesJSON),
	}
	if releaseDate.Valid {
		pricing.ReleaseDate = strings.TrimSpace(releaseDate.String)
	}
	if catalogOrder.Valid {
		order := int(catalogOrder.Int64)
		pricing.CatalogOrder = &order
	}
	if longContext.threshold.Valid {
		value := int(longContext.threshold.Int64)
		pricing.LongContextInputTokenThreshold = &value
	}
	pricing.LongContextInputTokenThresholdInclusive = longContext.thresholdInclusive.Valid && longContext.thresholdInclusive.Bool
	if longContext.inputMultiplier.Valid {
		value := longContext.inputMultiplier.Float64
		pricing.LongContextInputCostMultiplier = &value
	}
	if longContext.outputMultiplier.Valid {
		value := longContext.outputMultiplier.Float64
		pricing.LongContextOutputCostMultiplier = &value
	}
	applyUsageCatalogMediaPricing(&pricing, mediaPricingJSON)
	return CatalogPriceRow{
		Pricing:       pricing,
		VendorCode:    pricing.ProviderCode,
		PublicModel:   strings.TrimSpace(publicModel.String),
		UpstreamModel: upstream,
		Scope:         strings.TrimSpace(scope.String),
		Status:        strings.TrimSpace(status.String),
	}, true, nil
}

// usageCatalogLongContextScan 聚合 models 单表长上下文 4 列的可空扫描目标。
type usageCatalogLongContextScan struct {
	threshold          sql.NullInt64
	thresholdInclusive sql.NullBool
	inputMultiplier    sql.NullFloat64
	outputMultiplier   sql.NullFloat64
}

func nullFloatPtr(value sql.NullFloat64) *float64 {
	if !value.Valid {
		return nil
	}
	return &value.Float64
}

// usageCatalogModeFromEndpointModes 从 models.supported_endpoint_modes_json 反推
// 旧目录行 mode（与 gateway chain_catalog.go catalogDeriveLegacyModeAndProtocols
// 同优先级：rerank > video > audio > image_generation > embedding > responses >
// chat）。计数辅助 mode message_token_counting / count_tokens 是对话族附属接口，
// 不参与行主 mode 竞争，仅纯辅助行回落 embedding（2026-11-21 模型广场向量分类
// 复查定案；T244 口径对齐补 rerank/embeddings 分支与辅助拆分）。
func usageCatalogModeFromEndpointModes(raw string) string {
	var modes []string
	if strings.TrimSpace(raw) == "" || json.Unmarshal([]byte(raw), &modes) != nil {
		return ""
	}
	has := func(values ...string) bool {
		for _, mode := range modes {
			for _, value := range values {
				if mode == value {
					return true
				}
			}
		}
		return false
	}
	switch {
	case has("rerank_json"):
		return "rerank"
	case has("video_create", "video_get", "video_content", "video_cancel"):
		return "video"
	case has("audio_speech", "audio_transcription_json", "realtime_session"):
		return "audio"
	case has("images_json"):
		return "image_generation"
	case has("embeddings_json", "embed_content"):
		return "embedding"
	case has("responses_json", "responses_sse"):
		return "responses"
	case has("chat_json", "chat_sse", "messages_json", "messages_sse",
		"generate_content_json", "generate_content_sse",
		"interactions_json", "interactions_sse"):
		return "chat"
	case has("message_token_counting", "count_tokens"):
		// 纯辅助计数行（无任何主 mode 声明）回落 embedding；chat 行附属计数
		// 协议已在上方命中 chat，不改变行主类别。
		return "embedding"
	default:
		return "chat"
	}
}

func decodeUsageCatalogStringList(raw sql.NullString) []string {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil
	}
	var decoded []string
	if json.Unmarshal([]byte(raw.String), &decoded) != nil {
		return nil
	}
	return decoded
}

func decodeUsageCatalogTierPrices(raw sql.NullString) billing.ServiceTierPrices {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil
	}
	var decoded map[string]billing.PriceSet
	if json.Unmarshal([]byte(raw.String), &decoded) != nil || len(decoded) == 0 {
		return nil
	}
	return decoded
}

// applyUsageCatalogMediaPricing 解析 models.media_pricing_json（运行时唯一
// 权威）。空串/缺列 = legacy；结构非法不回落 legacy 猜测，标记
// mediaPricingInvalid 后该行按无价处理（AC-016）。
func applyUsageCatalogMediaPricing(pricing *billing.Pricing, raw sql.NullString) {
	if pricing == nil || !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return
	}
	parsed, err := mediapricing.Parse([]byte(raw.String))
	if err != nil {
		pricing.MediaPricingInvalid = true
		return
	}
	if mode := strings.TrimSpace(pricing.Mode); mode != "" {
		if err := parsed.ValidateForMappedMode(mode); err != nil {
			pricing.MediaPricingInvalid = true
			return
		}
	}
	pricing.MediaPricing = parsed
}

// priceUsageFromWriterInput 把冻结输入投影到 resolver 的计量维度。
func priceUsageFromWriterInput(input usagewriter.UsageRecordInput) PriceUsage {
	return PriceUsage{
		InputTokens:        input.InputTokens,
		OutputTokens:       input.OutputTokens,
		CacheReadTokens:    input.CacheReadTokens,
		CacheWriteTokens:   input.CacheWriteTokens,
		CacheWrite1hTokens: input.CacheWrite1hTokens,
		ThinkingTokens:     input.ThinkingTokens,
		InputImageTokens:   input.InputImageTokens,
		OutputImageTokens:  input.OutputImageTokens,
		InputAudioTokens:   input.InputAudioTokens,
		OutputAudioTokens:  input.OutputAudioTokens,
		OutputImageCount:   input.OutputImageCount,
		TtsInputChars:      input.TtsInputChars,
		AudioInputSeconds:  input.AudioInputSeconds,
		OutputVideoSeconds: input.OutputVideoSeconds,
		VideoCalls:         input.VideoCalls,
		ResolutionTier:     input.ResolutionTier,
		QuantitySource:     input.QuantitySource,
	}
}

// writerBreakdownFromBilling 把共享计费引擎快照转换为 usagewriter 落库形状。
func writerBreakdownFromBilling(breakdown *billing.CostBreakdown) *usagewriter.CostBreakdown {
	if breakdown == nil {
		return nil
	}
	out := &usagewriter.CostBreakdown{
		Currency:                 breakdown.Currency,
		BillingPolicy:            breakdown.BillingPolicy,
		InputCostUsd:             breakdown.InputCostUsd,
		OutputCostUsd:            breakdown.OutputCostUsd,
		InputUsdPer1M:            breakdown.InputUsdPer1M,
		OutputUsdPer1M:           breakdown.OutputUsdPer1M,
		CacheReadCostUsd:         breakdown.CacheReadCostUsd,
		CacheReadUsdPer1M:        breakdown.CacheReadUsdPer1M,
		CacheWriteCostUsd:        breakdown.CacheWriteCostUsd,
		CacheWriteUsdPer1M:       breakdown.CacheWriteUsdPer1M,
		CacheWrite1hCostUsd:      breakdown.CacheWrite1hCostUsd,
		CacheWrite1hUsdPer1M:     breakdown.CacheWrite1hUsdPer1M,
		ThinkingTokens:           breakdown.ThinkingTokens,
		InputImageCostUsd:        breakdown.InputImageCostUsd,
		OutputImageCostUsd:       breakdown.OutputImageCostUsd,
		InputImageUsdPer1M:       breakdown.InputImageUsdPer1M,
		OutputImageUsdPer1M:      breakdown.OutputImageUsdPer1M,
		InputAudioCostUsd:        breakdown.InputAudioCostUsd,
		OutputAudioCostUsd:       breakdown.OutputAudioCostUsd,
		InputAudioUsdPer1M:       breakdown.InputAudioUsdPer1M,
		OutputAudioUsdPer1M:      breakdown.OutputAudioUsdPer1M,
		OutputImageUnitCostUsd:   breakdown.OutputImageUnitCostUsd,
		OutputUsdPerImage:        breakdown.OutputUsdPerImage,
		AccountChargeUsd:         breakdown.AccountChargeUsd,
		Multiplier:               breakdown.Multiplier,
		ServiceTierPricingSource: string(breakdown.ServiceTierPricingSource),
		ServiceTierMultiplier:    breakdown.ServiceTierMultiplier,
	}
	if len(breakdown.LineItems) > 0 {
		out.LineItems = make([]usagewriter.CostLineItem, 0, len(breakdown.LineItems))
		for _, item := range breakdown.LineItems {
			out.LineItems = append(out.LineItems, usagewriter.CostLineItem{
				Key:              item.Key,
				Kind:             string(item.Kind),
				Label:            item.Label,
				Quantity:         item.Quantity,
				Unit:             item.Unit,
				UnitSize:         item.UnitSize,
				UnitPriceUsd:     item.UnitPriceUsd,
				CostUsd:          item.CostUsd,
				Tier:             item.Tier,
				BaseUnitPriceUsd: item.BaseUnitPriceUsd,
				Multiplier:       item.Multiplier,
				QuantitySource:   item.QuantitySource,
			})
		}
	}
	return out
}
