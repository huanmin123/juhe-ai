package directproxymigration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// familySharedInfo 是 account_families.shared_config 顶层对象中迁移关心的
// 两个键的探测结果（共享配置其余字段由 canonical 序列化原样保留）。
type familySharedInfo struct {
	HasProfileKey  bool
	ProfileEmpty   bool // 键存在但值为 null 或空串（含纯空白）
	ProfileID      string
	ProfileInvalid bool // 键存在但既非字符串也非 null

	HasPoolKey  bool
	PoolID      string // 空串表示键值为 null/空串；非空为池引用
	PoolInvalid bool   // 键存在但非字符串/非 null（按 dangling 类报告，不阻断）
}

// parseObject 把 shared_config 文本解析为顶层 JSON 对象；非法/非对象错误。
func parseFamilyConfigObject(raw string) (map[string]json.RawMessage, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("shared_config 为空串")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return nil, fmt.Errorf("shared_config 不是合法 JSON 对象: %w", err)
	}
	if obj == nil {
		return nil, errors.New("shared_config 不是 JSON 对象")
	}
	return obj, nil
}

func isJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

// parseStringOrNull 解析 JSON 字符串/null；返回 (字符串值, 是否null, 是否合法)。
func parseStringOrNull(raw json.RawMessage) (string, bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return "", true, true
	}
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false, false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", false, false
	}
	return s, false, true
}

// inspectFamilySharedConfig 探测旧直连键与新池键的引用状态。
func inspectFamilySharedConfig(raw string) (familySharedInfo, error) {
	obj, err := parseFamilyConfigObject(raw)
	if err != nil {
		return familySharedInfo{}, err
	}
	info := familySharedInfo{}
	if rawProfile, exists := obj[familySharedProxyProfileKey]; exists {
		info.HasProfileKey = true
		value, isNull, ok := parseStringOrNull(rawProfile)
		switch {
		case !ok:
			info.ProfileInvalid = true
		case isNull:
			info.ProfileEmpty = true
		default:
			trimmed := strings.TrimSpace(value)
			if trimmed == "" {
				info.ProfileEmpty = true
			} else {
				info.ProfileID = trimmed
			}
		}
	}
	if rawPool, exists := obj[familySharedProxyPoolKey]; exists {
		info.HasPoolKey = true
		value, isNull, ok := parseStringOrNull(rawPool)
		switch {
		case !ok:
			info.PoolInvalid = true
		case isNull:
			// PoolID 保持空串
		default:
			info.PoolID = strings.TrimSpace(value)
		}
	}
	return info, nil
}

// sharedFieldKind 描述 canonical FamilySharedConfig 字段在 json.Marshal
// omitempty 语义下的省略规则。
type sharedFieldKind int

const (
	sharedFieldString sharedFieldKind = iota
	sharedFieldArray
	sharedFieldAny
	sharedFieldNullableBool
)

// canonicalFamilySharedFields 是网关 accountscore.FamilySharedConfig 的字段
// 顺序与 omitempty 语义镜像（shared_config 是父层 canonical JSON，字段顺序
// 影响 family PATCH 的 canonical 比较）。迁移包不能导入 gateway 主模块，
// 故在此维护同序声明；任何一端变更必须同步另一端。
var canonicalFamilySharedFields = []struct {
	key  string
	kind sharedFieldKind
}{
	{"protocols", sharedFieldArray},
	{"testProtocol", sharedFieldString},
	{"supportedModels", sharedFieldArray},
	{"healthCheckModel", sharedFieldString},
	{familySharedProxyPoolKey, sharedFieldString},
	{"tags", sharedFieldArray},
	{"availabilitySchedule", sharedFieldAny},
	{"temporaryUnavailableContinuousProbeEnabled", sharedFieldNullableBool},
	{"backgroundProbeEnabled", sharedFieldNullableBool},
	{"modelMappings", sharedFieldArray},
	{"serviceTierOverride", sharedFieldString},
	{"reasoningEffortOverride", sharedFieldString},
	{"errorPolicyRules", sharedFieldArray},
	{"errorHandlingRuleOverrides", sharedFieldArray},
	{"responseInspectionRules", sharedFieldArray},
}

// compactJSON 清除字段值中的多余空白，保持键值原样。
func compactJSON(raw json.RawMessage) (json.RawMessage, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, err
	}
	return json.RawMessage(buf.Bytes()), nil
}

// includeCanonicalField 判定字段是否按 Go encoding/json omitempty 语义输出。
func includeCanonicalField(kind sharedFieldKind, raw json.RawMessage) (bool, error) {
	switch kind {
	case sharedFieldString:
		trimmed := bytes.TrimSpace(raw)
		if string(trimmed) == "null" {
			return false, nil
		}
		if len(trimmed) > 0 && trimmed[0] == '"' {
			var s string
			if err := json.Unmarshal(trimmed, &s); err != nil {
				return false, err
			}
			return s != "", nil
		}
		// 类型异常的非空值保留原样（避免迁移静默丢数据）；合法数据不会走到。
		return true, nil
	case sharedFieldArray:
		trimmed := bytes.TrimSpace(raw)
		if string(trimmed) == "null" {
			return false, nil
		}
		if len(trimmed) > 0 && trimmed[0] == '[' {
			var items []json.RawMessage
			if err := json.Unmarshal(trimmed, &items); err != nil {
				return true, nil // 合法 JSON 数组不会解析失败
			}
			return len(items) > 0, nil
		}
		return true, nil
	case sharedFieldAny:
		return !isJSONNull(raw), nil
	case sharedFieldNullableBool:
		return !isJSONNull(raw), nil
	default:
		return true, nil
	}
}

// serializeCanonicalFamilySharedConfig 按 canonical 键序输出顶层对象：
// 已知字段按声明顺序与 omitempty 规则输出，未知字段按字典序追加在末尾以
// 保留历史数据（不静默丢失）。
func serializeCanonicalFamilySharedConfig(obj map[string]json.RawMessage) (string, error) {
	known := make(map[string]bool, len(canonicalFamilySharedFields))
	parts := make([][]byte, 0, len(obj))
	writePart := func(key string, raw json.RawMessage) error {
		compacted, err := compactJSON(raw)
		if err != nil {
			return fmt.Errorf("canonical 序列化字段 %s 失败: %w", key, err)
		}
		keyJSON, err := json.Marshal(key)
		if err != nil {
			return err
		}
		part := make([]byte, 0, len(keyJSON)+1+len(compacted))
		part = append(part, keyJSON...)
		part = append(part, ':')
		part = append(part, compacted...)
		parts = append(parts, part)
		return nil
	}
	for _, field := range canonicalFamilySharedFields {
		known[field.key] = true
		raw, exists := obj[field.key]
		if !exists {
			continue
		}
		include, err := includeCanonicalField(field.kind, raw)
		if err != nil {
			return "", err
		}
		if !include {
			continue
		}
		if err := writePart(field.key, raw); err != nil {
			return "", err
		}
	}
	unknown := make([]string, 0)
	for key := range obj {
		if known[key] || key == familySharedProxyProfileKey {
			continue
		}
		unknown = append(unknown, key)
	}
	sort.Strings(unknown)
	for _, key := range unknown {
		if err := writePart(key, obj[key]); err != nil {
			return "", err
		}
	}
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, part := range parts {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(part)
	}
	buf.WriteByte('}')
	return buf.String(), nil
}

// rewriteFamilySharedConfig 把旧直连代理键从 shared_config 删除并按 canonical
// 键序重序列化。hasMapping=true（旧键为非空串）时把映射到的 proxyPoolId 写入
// 池键（覆盖既有空值；非空双键已被 Preflight 阻断）；hasMapping=false（旧键为
// ""/null）只删旧键，不动既有池键。
func rewriteFamilySharedConfig(raw string, mappedPoolID string, hasMapping bool) (string, error) {
	obj, err := parseFamilyConfigObject(raw)
	if err != nil {
		return "", err
	}
	info, err := inspectFamilySharedConfig(raw)
	if err != nil {
		return "", err
	}
	if info.ProfileInvalid {
		return "", fmt.Errorf("shared_config 的 %s 不是字符串或 null", familySharedProxyProfileKey)
	}
	delete(obj, familySharedProxyProfileKey)
	if hasMapping {
		mappedPoolID = strings.TrimSpace(mappedPoolID)
		if mappedPoolID == "" {
			return "", errors.New("映射到空代理池 ID")
		}
		encoded, err := json.Marshal(mappedPoolID)
		if err != nil {
			return "", err
		}
		obj[familySharedProxyPoolKey] = json.RawMessage(encoded)
	}
	return serializeCanonicalFamilySharedConfig(obj)
}
