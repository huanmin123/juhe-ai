package accounts

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// The account view already contains the live list overlay. This early check
// only gives the user immediate feedback. The executor must still acquire the
// actual shared slot atomically after the task leaves the queue.
func (d *Deps) checkHealthVerificationCapacity(w http.ResponseWriter, item ListItem) bool {
	code, message := verificationCapacityBlock(item, d.Store.now())
	if code == "" {
		return true
	}
	kernel.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"code": code, "message": message})
	return false
}

func verificationCapacityBlock(item ListItem, now time.Time) (string, string) {
	if item.Status == "disabled" {
		return "account_disabled", "账户已停用，无法验证"
	}
	if item.CooldownUntil != nil {
		if until, err := time.Parse(time.RFC3339Nano, *item.CooldownUntil); err == nil && until.After(now) {
			return "account_cooldown", "账户正在冷却，请稍后验证"
		}
	}
	if item.ConcurrencyLimit > 0 && item.CurrentConcurrency >= item.ConcurrencyLimit {
		return "account_concurrency_limit", "账户并发已满，请稍后验证"
	}
	if item.RPMLimit > 0 && item.RPMCurrent >= item.RPMLimit {
		return "account_rpm_limit", "账户每分钟请求次数已达上限，请稍后验证"
	}
	return "", ""
}

// HealthVerificationLimits reloads current source limits immediately before
// dispatch. An authorized instance must never consume an independent slot.
func (s *Store) HealthVerificationLimits(ctx context.Context, id string, revision int64) (int, int, error) {
	var item ListItem
	var cooldown sql.NullString
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT concurrency_limit, rpm_limit, status, cooldown_until
		FROM `+s.table("accounts")+` WHERE id = ? AND config_revision = ? AND deleted_at IS NULL
		AND authorization_instance_source_account_id IS NULL`), id, revision).
		Scan(&item.ConcurrencyLimit, &item.RPMLimit, &item.Status, &cooldown)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, errors.New("账户配置或权限已变更，请刷新后重试")
	}
	if err != nil {
		return 0, 0, err
	}
	item.CooldownUntil = nullPtrString(cooldown)
	if _, message := verificationCapacityBlock(item, s.now()); message != "" {
		return 0, 0, errors.New(message)
	}
	return item.ConcurrencyLimit, item.RPMLimit, nil
}
