package accounts

// 父账户整族删除（AI账户父子账户与多Key容器设计 §8.1）：锁父行与全部子账户，
// 子账户复用普通删除清理链软删，父容器同事务软删；任一失败整体回滚。

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// DeleteFamilyResult 是整族删除响应（成员 ID 列表供前端刷新聚合）。
type DeleteFamilyResult struct {
	FamilyID             string   `json:"familyId"`
	DeletedAccountIDs    []string `json:"deletedAccountIds"`
	ownerSystemAccountID string
	familyName           string
}

// DeleteFamily 软删父容器与全部子账户。
func (s *Store) DeleteFamily(ctx context.Context, access AccessScope, familyID string) (*DeleteFamilyResult, error) {
	ctx = ensureCtx(ctx)
	familyID = strings.TrimSpace(familyID)
	if familyID == "" {
		return nil, &FamilyNotFoundError{}
	}
	var result *DeleteFamilyResult
	familyOwner := ""
	familyName := ""
	_, err := retryAccountWriteTx(func() (struct{}, error) {
		tx, beginErr := s.db.BeginTx(ctx, nil)
		if beginErr != nil {
			return struct{}{}, beginErr
		}
		defer tx.Rollback()
		owner, ownerErr := s.familyOwnerForAccess(ctx, tx, familyID, access)
		if ownerErr != nil {
			return struct{}{}, ownerErr
		}
		familyOwner = owner
		if lockErr := tx.QueryRowContext(ctx, s.bind(`SELECT name FROM `+s.table("account_families")+`
			WHERE id = ? AND deleted_at IS NULL FOR UPDATE`), familyID).Scan(&familyName); errors.Is(lockErr, sql.ErrNoRows) {
			return struct{}{}, &FamilyNotFoundError{}
		} else if lockErr != nil {
			return struct{}{}, lockErr
		}
		memberIDs, memberErr := s.lockFamilyMembersForPatch(ctx, tx, familyID)
		if memberErr != nil {
			return struct{}{}, memberErr
		}
		deletedIDs := []string{}
		for _, member := range memberIDs {
			ids, _, _, deleteErr := s.softDeleteAccountInTx(ctx, tx, member.id, access)
			if deleteErr != nil {
				return struct{}{}, deleteErr
			}
			deletedIDs = append(deletedIDs, ids...)
		}
		nowISO := isoMillis(s.now())
		if _, updateErr := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_families")+`
			SET deleted_at = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL`),
			nowISO, nowISO, familyID); updateErr != nil {
			return struct{}{}, updateErr
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return struct{}{}, commitErr
		}
		result = &DeleteFamilyResult{
			FamilyID: familyID, DeletedAccountIDs: deletedIDs,
			ownerSystemAccountID: familyOwner, familyName: familyName,
		}
		return struct{}{}, nil
	})
	if err != nil {
		return nil, err
	}
	s.finishDeleteSideEffects(ctx, result.DeletedAccountIDs)
	return result, nil
}
