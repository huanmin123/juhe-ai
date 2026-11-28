// Public target resolution, ported from
// external-public-account-push.target.ts: requirePublicTarget (read-only
// lookup), ensureTargetSystemAccount (auto-create with a random secret),
// resolvePublicOwnedResourceTarget, ensureTargetGroup / findExistingTargetGroup
// and the provider availability prechecks.
package aipublic

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/groups"
)

// ownerLookup mirrors the findPublicXxxOwnerById projections.
type ownerLookup struct {
	ID              string
	SystemAccountID string
}

// ResolvedPublicTarget mirrors PublicPushResolvedTarget with the public
// target summary pre-rendered.
type ResolvedPublicTarget struct {
	Public          PublicTarget
	Account         authsys.AccountSummary
	Created         bool
	SystemAccountID string
}

// publicTargetSuperAdminMessage 是外部集成面禁止操作超管的统一文案。
const publicTargetSuperAdminMessage = "外部集成不能操作超级管理员账户"

// rejectPublicSuperAdminTarget 阻断外部集成面把内置超管当作 target。
// 公开接口 token 是机器对机器凭据，设计上只服务普通用户命名空间的资源；
// 允许 target=sys_admin 等于把超管账户池暴露给外部系统（安全审计 SEC2）。
func rejectPublicSuperAdminTarget(account authsys.AccountSummary) error {
	if account.Role == "super_admin" || account.ID == "sys_admin" {
		return errors.New(publicTargetSuperAdminMessage)
	}
	return nil
}

// requirePublicTarget mirrors requirePublicTargetAsync: empty username throws
// 目标用户不能为空; a missing account throws 目标用户不存在：<username>.
func (d *Deps) requirePublicTarget(ctx context.Context, usernameInput string) (*ResolvedPublicTarget, error) {
	username := usernameInput
	if username == "" {
		return nil, errors.New("目标用户不能为空")
	}
	account, err := d.SystemAccounts.FindByUsername(ctx, username)
	if err != nil {
		return nil, err
	}
	if account.ID == "" {
		return nil, errors.New("目标用户不存在：" + username)
	}
	if err := rejectPublicSuperAdminTarget(account); err != nil {
		return nil, err
	}
	return &ResolvedPublicTarget{
		Public: PublicTarget{
			Username: account.Username, DisplayName: account.DisplayName,
			SystemAccountID: account.ID, Created: false,
		},
		Account:         account,
		SystemAccountID: account.ID,
	}, nil
}

// ensureTargetSystemAccount mirrors ensureTargetSystemAccountAsync: reuse the
// existing account or create one ("由公开接口自动创建", random password,
// must_change_password). The Go store runs the create in its own transaction
// (Node wraps the whole push in one transaction; tracked as a composition
// difference in the slice report).
func (d *Deps) ensureTargetSystemAccount(ctx context.Context, username string, displayName *string) (*ResolvedPublicTarget, error) {
	if username == "" {
		return nil, errors.New("目标用户不能为空")
	}
	account, err := d.SystemAccounts.FindByUsername(ctx, username)
	if err != nil {
		return nil, err
	}
	if account.ID != "" {
		if err := rejectPublicSuperAdminTarget(account); err != nil {
			return nil, err
		}
		return &ResolvedPublicTarget{
			Public: PublicTarget{
				Username: account.Username, DisplayName: account.DisplayName,
				SystemAccountID: account.ID, Created: false,
			},
			Account:         account,
			SystemAccountID: account.ID,
		}, nil
	}
	name := username
	if displayName != nil && *displayName != "" {
		name = *displayName
	}
	password, err := randomSecret()
	if err != nil {
		return nil, err
	}
	created, err := d.SystemAccounts.Create(ctx, authsys.CreateInput{
		Username:           username,
		DisplayName:        name,
		Description:        strPtr("由公开接口自动创建"),
		Role:               "user",
		Status:             "active",
		MustChangePassword: boolPtr(true),
		Password:           password,
	})
	if err != nil {
		return nil, err
	}
	summary, err := d.SystemAccounts.FindByID(ctx, created.ID)
	if err != nil {
		return nil, err
	}
	if summary.ID == "" {
		return nil, errors.New("目标用户创建失败")
	}
	return &ResolvedPublicTarget{
		Public: PublicTarget{
			Username: summary.Username, DisplayName: summary.DisplayName,
			SystemAccountID: summary.ID, Created: true,
		},
		Account:         summary,
		Created:         true,
		SystemAccountID: summary.ID,
	}, nil
}

// resolveOwnedTarget mirrors resolvePublicOwnedResourceTargetAsync: with a
// username the named account must own the resource; without one the owner
// account itself is the target.
func (d *Deps) resolveOwnedTarget(ctx context.Context, username string, hasUsername bool, owner *ownerLookup) (*ResolvedPublicTarget, error) {
	if owner == nil {
		return nil, nil
	}
	var account authsys.AccountSummary
	var err error
	if hasUsername && username != "" {
		account, err = d.SystemAccounts.FindByUsername(ctx, username)
	} else {
		account, err = d.SystemAccounts.FindByID(ctx, owner.SystemAccountID)
	}
	if err != nil {
		return nil, err
	}
	if account.ID == "" || account.ID != owner.SystemAccountID {
		return nil, nil
	}
	// update/delete 面按 owner 直达（可省略 targetUsername）：同一道超管
	// 守卫必须覆盖这里，否则外部 token 仍能改/删超管名下的账户、Key、分组、
	// 路由策略与超级分组成员（安全审计 SEC2 update/delete 面）。
	if err := rejectPublicSuperAdminTarget(account); err != nil {
		return nil, err
	}
	return &ResolvedPublicTarget{
		Public: PublicTarget{
			Username: account.Username, DisplayName: account.DisplayName,
			SystemAccountID: account.ID, Created: false,
		},
		Account:         account,
		SystemAccountID: account.ID,
	}, nil
}

// findExistingTargetGroup mirrors findExistingTargetGroupAsync: the option
// list filtered by case-insensitive name equality. 组无 provider 维度（设计
// §8）：providerCode 仅保留兼容签名，不参与匹配。
func (d *Deps) findExistingTargetGroup(ctx context.Context, ownerID, providerCode, groupName string) (*groups.OptionSummary, error) {
	if groupName == "" {
		return nil, errors.New("目标分组不能为空")
	}
	options, err := d.Groups.Options(ctx, groups.AccessScope{ViewerID: ownerID}, groups.OptionsQuery{
		Keyword: groupName,
		Limit:   20,
	})
	if err != nil {
		return nil, err
	}
	for index := range options {
		option := options[index]
		if sameText(option.Name, groupName) {
			return &option, nil
		}
	}
	return nil, nil
}

// ensureTargetGroup mirrors ensureTargetGroupAsync: find or create the
// personal group (description 由公开接口自动创建).
func (d *Deps) ensureTargetGroup(ctx context.Context, ownerID, providerCode, groupName string) (*groups.Detail, bool, error) {
	existing, err := d.findExistingTargetGroup(ctx, ownerID, providerCode, groupName)
	if err != nil {
		return nil, false, err
	}
	access := groups.AccessScope{ViewerID: ownerID}
	if existing != nil {
		detail, err := d.Groups.FindDetail(ctx, existing.ID, access)
		if err != nil {
			return nil, false, err
		}
		if detail == nil {
			return nil, false, errors.New("目标分组不存在")
		}
		return detail, false, nil
	}
	name := groupName
	provider := providerCode
	description := "由公开接口自动创建"
	groupType := "personal"
	created, err := d.Groups.Create(ctx, groups.MutationInput{
		Name: &name, ProviderCode: &provider, Description: &description, GroupType: &groupType,
	}, access)
	if err != nil {
		return nil, false, err
	}
	detail, err := d.Groups.FindDetail(ctx, created.ID, access)
	if err != nil || detail == nil {
		return nil, false, err
	}
	return detail, true, nil
}

// ---------------------------------------------------------------------------
// Provider availability (assertProviderCodeEnabled / requireProviderProtocolProfile).
// ---------------------------------------------------------------------------

type providerProfile struct {
	ID           string
	ProviderCode string
	Name         string
	Enabled      bool
	AccountTypes []string
}

// assertProviderCodeEnabled mirrors assertProviderCodeEnabledAsync.
func (d *Deps) assertProviderCodeEnabled(ctx context.Context, providerCode string) error {
	_, err := d.loadProvider(ctx, providerCode)
	return err
}

// loadProvider mirrors the listProviders().find(code) + enabled checks. 目标
// schema（§9.1）：供应商读 vendors 单表；通用连接器（generic_http）与空 vendor
// 已退场，九厂商之外一律按未注册拒绝。
func (d *Deps) loadProvider(ctx context.Context, providerCode string) (enabled bool, err error) {
	var providerEnabled int64
	queryErr := d.db().QueryRowContext(ctx, d.bind(`SELECT enabled FROM `+d.table("vendors")+`
		WHERE code = ? LIMIT 1`), providerCode).Scan(&providerEnabled)
	if errors.Is(queryErr, sql.ErrNoRows) {
		return false, errors.New("不支持的供应商：" + providerCode)
	}
	if queryErr != nil {
		return false, queryErr
	}
	if providerEnabled != 1 {
		return false, errors.New("供应商已停用：" + providerCode)
	}
	return true, nil
}

// requireProviderProfile mirrors requireProviderProtocolProfile. 目标 schema
// （§9.3）已删除 provider_protocol_profiles：档案身份按 vendor 派生（
// publicProfileIDForVendor），只校验 vendor 可用与档案 ID 归属，账户类型允许集
// 由 §1.1 registry 派生（与 oauthmgmt / 导入链同口径）。
func (d *Deps) requireProviderProfile(ctx context.Context, providerCode string, profileID string) (*providerProfile, error) {
	if profileID == "" {
		return nil, errors.New("providerProtocolProfileId 不能为空")
	}
	if _, err := d.loadProvider(ctx, providerCode); err != nil {
		return nil, err
	}
	expected := publicProfileIDForVendor(providerCode)
	if expected == "" || profileID != expected {
		return nil, errors.New("供应商未配置协议档案：" + providerCode)
	}
	types := []string{"api_key", "oauth"}
	if providerCode == "gemini" {
		types = []string{"api_key", "google_oauth"}
	}
	return &providerProfile{ID: profileID, ProviderCode: providerCode, Name: profileID, Enabled: true, AccountTypes: types}, nil
}

// assertSupportedPushAccountType mirrors assertSupportedPushAccountType.
func assertSupportedPushAccountType(accountType string, profile *providerProfile) error {
	if accountType == "" {
		return errors.New("账号类型不能为空")
	}
	if accountType != "api_key" {
		return errors.New("账号新增仅支持 API Key 账户")
	}
	if profile != nil && !containsString(profile.AccountTypes, "api_key") {
		return errors.New("当前供应商不支持 API Key 账户")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Owner lookups (findPublicGroupOwnerById / findPublicApiKeyOwnerById /
// findPublicAccountOwnerById / findRouteStrategyMutationVersion).
// ---------------------------------------------------------------------------

func (d *Deps) findGroupOwnerByID(ctx context.Context, groupID string) (*ownerLookup, error) {
	var lookup ownerLookup
	err := d.db().QueryRowContext(ctx, d.bind(`SELECT id, system_account_id FROM `+d.table("groups")+`
		WHERE id = ? LIMIT 1`), groupID).Scan(&lookup.ID, &lookup.SystemAccountID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &lookup, nil
}

func (d *Deps) findApiKeyOwnerByID(ctx context.Context, apiKeyID string) (*ownerLookup, error) {
	var lookup ownerLookup
	err := d.db().QueryRowContext(ctx, d.bind(`SELECT id, system_account_id FROM `+d.table("api_keys")+`
		WHERE id = ? LIMIT 1`), apiKeyID).Scan(&lookup.ID, &lookup.SystemAccountID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &lookup, nil
}

func (d *Deps) findAccountOwnerByID(ctx context.Context, accountID string) (*ownerLookup, error) {
	var lookup ownerLookup
	err := d.db().QueryRowContext(ctx, d.bind(`SELECT id, system_account_id FROM `+d.table("accounts")+`
		WHERE id = ? AND deleted_at IS NULL LIMIT 1`), accountID).Scan(&lookup.ID, &lookup.SystemAccountID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &lookup, nil
}

func (d *Deps) findStrategyOwnerByID(ctx context.Context, strategyID string) (*strategyOwnerLookup, error) {
	var lookup strategyOwnerLookup
	err := d.db().QueryRowContext(ctx, d.bind(`SELECT id, system_account_id, updated_at FROM `+d.table("route_strategies")+`
		WHERE id = ? LIMIT 1`), strategyID).Scan(&lookup.ID, &lookup.SystemAccountID, &lookup.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &lookup, nil
}

// strategyOwnerLookup mirrors findPublicRouteStrategyOwnerByIdAsync (the
// updatedAt feeds the expected-version of the patch).
type strategyOwnerLookup struct {
	ID              string
	SystemAccountID string
	UpdatedAt       string
}

// ---------------------------------------------------------------------------
// Error rendering + small value helpers.
// ---------------------------------------------------------------------------

// serviceMessage mirrors `error instanceof Error ? error.message : fallback`.
func serviceMessage(err error, fallback string) string {
	if err != nil && err.Error() != "" {
		return err.Error()
	}
	return fallback
}

// writeServiceError mirrors the route error mapping: 不存在 -> 404,
// 已存在/重复 -> 409, otherwise 400. v27 冲突码（自定义模型与模型映射设计
// §11.5/§11.6）：account_support_item_in_use / account_public_model_conflict
// 一律 409（routes.go 管理面同码同状态），先于文案启发式判定。
func (d *Deps) writeServiceError(w http.ResponseWriter, err error, fallback string) {
	message := serviceMessage(err, fallback)
	var validation *accountscore.ValidationError
	if errors.As(err, &validation) {
		switch validation.Code {
		case accountscore.CodeSupportItemInUse, accountscore.CodeAccountPublicModelConflict:
			writeConflict(w, message)
			return
		}
	}
	switch {
	case strings.Contains(message, "不存在"):
		d.writeNotFoundEnvelope(w, message)
	case strings.Contains(message, "已存在"), strings.Contains(message, "重复"):
		writeConflict(w, message)
	default:
		kernelWriteBadRequest(w, message)
	}
}

func writeConflict(w http.ResponseWriter, message string) {
	kernelWriteError(w, http.StatusConflict, message)
}

func kernelWriteError(w http.ResponseWriter, status int, message string) {
	kernelWriteErrorStatus(w, status, message)
}

// randomSecret mirrors autoCreatedTargetPasswordHash's random 18-byte
// base64url password (the hash itself is the store's Node-compatible bcrypt).
func randomSecret() (string, error) {
	buf := make([]byte, 18)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64URLEncode(buf), nil
}

func boolPtr(value bool) *bool { return &value }
