package gatewaydispatch

// 父子账户 P4 族级锁死切换边界定向单测（父子账户设计 §16.3）：请求首次
// 派发到 lock_enabled 族后，只允许在本族子账户之间切换；族内耗尽返回
// FamilyLockHoldError，禁止切到其他族候选。

import (
	"context"
	"net/http"
	"testing"
)

func familyLockAccounts(firstFamily, secondFamily string) []AccountCandidate {
	accounts := testAccounts("a-1", "a-2")
	accounts[0].FamilyID = firstFamily
	accounts[0].FamilyLockEnabled = true
	accounts[1].FamilyID = secondFamily
	accounts[1].FamilyLockEnabled = true
	return accounts
}

// TestFamilyLockHoldBlocksCrossFamilySwitch：a-1 失败后 a-2 属于其他族，
// 不得被尝试；整池以 FamilyLockHoldError 失败闭合。
func TestFamilyLockHoldBlocksCrossFamilySwitch(t *testing.T) {
	engine, _, a1Hits, a2Hits := newLockHoldEngine(t, http.StatusInternalServerError)
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)

	_, err := engine.FetchFirstAvailableUpstream(context.Background(),
		fastDispatchArgs(t, req, familyLockAccounts("fam_locked", "fam_other")))

	var familyHold *FamilyLockHoldError
	if !errorsAs(err, &familyHold) {
		t.Fatalf("expected FamilyLockHoldError, got %v", err)
	}
	if familyHold.FamilyID != "fam_locked" || familyHold.AccountID != "a-1" {
		t.Fatalf("族级锁死错误字段错误: %+v", familyHold)
	}
	if a1Hits.Load() == 0 {
		t.Fatal("锁死族账户必须被真实尝试")
	}
	if hits := a2Hits.Load(); hits != 0 {
		t.Fatalf("其他族 a-2 命中 = %d，族级锁死不得跨族切换", hits)
	}
}

// TestFamilyLockAllowsSameFamilySwitch：a-1 失败后 a-2 属于同族，允许切换
// 并由 a-2 成功返回。
func TestFamilyLockAllowsSameFamilySwitch(t *testing.T) {
	engine, _, a1Hits, a2Hits := newLockHoldEngine(t, http.StatusInternalServerError)
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)

	result, err := engine.FetchFirstAvailableUpstream(context.Background(),
		fastDispatchArgs(t, req, familyLockAccounts("fam_same", "fam_same")))
	if err != nil {
		t.Fatalf("同族切换应成功: %v", err)
	}
	if result.Account.ID != "a-2" {
		t.Fatalf("应由同族 a-2 成功，实际 %q", result.Account.ID)
	}
	if a1Hits.Load() == 0 || a2Hits.Load() == 0 {
		t.Fatalf("同族两账户都应被尝试: a1=%d a2=%d", a1Hits.Load(), a2Hits.Load())
	}
}

// 引擎先返回 HTTP 200，响应层随后判定需要重派。下一轮只能命中同族兄弟，
// 最终交接的锁定账户仍应是首轮账户。
func TestFamilyLockAfterResponseHeaders(t *testing.T) {
	engine, _, firstHits, siblingHits := newLockHoldEngine(t, http.StatusOK)
	req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)
	accounts := familyLockAccounts("locked", "locked")
	first := fastDispatchArgs(t, req, accounts)
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	_ = result.Response.Body.Close()
	result.ReleaseConcurrency()
	if result.Account.ID != "a-1" || first.RequestCoordination.FamilyLockAccountID != "a-1" || first.RequestCoordination.FamilyLockFamilyID != "locked" {
		t.Fatal("首轮 200 必须带出原族和首账户")
	}

	second := fastDispatchArgs(t, req, accounts[1:])
	second.RequestCoordination.FamilyLockFamilyID = first.RequestCoordination.FamilyLockFamilyID
	second.RequestCoordination.FamilyLockAccountID = first.RequestCoordination.FamilyLockAccountID
	result, err = engine.FetchFirstAvailableUpstream(context.Background(), second)
	if err != nil {
		t.Fatal(err)
	}
	_ = result.Response.Body.Close()
	result.ReleaseConcurrency()
	if result.Account.ID != "a-2" || firstHits.Load() != 1 || siblingHits.Load() != 1 ||
		second.RequestCoordination.FamilyLockAccountID != "a-1" || second.RequestCoordination.FamilyLockFamilyID != "locked" {
		t.Fatalf("同族重派错误：account=%q firstHits=%d siblingHits=%d lock=%q/%q", result.Account.ID,
			firstHits.Load(), siblingHits.Load(), second.RequestCoordination.FamilyLockFamilyID, second.RequestCoordination.FamilyLockAccountID)
	}
}

// TestFamilyLockSurvivesEngineReentry：族级锁死边界跟随请求 coordination，
// 同一请求的后续引擎调用不得重新选族；第二次调用只剩其他族候选时必须继续
// 返回原族 hold，而不是尝试其他族。
func TestFamilyLockSurvivesEngineReentry(t *testing.T) {
	engine, _, _, a2Hits := newLockHoldEngine(t, http.StatusInternalServerError)
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	accounts := familyLockAccounts("fam_locked", "fam_other")
	firstArgs := fastDispatchArgs(t, req, accounts)

	_, err := engine.FetchFirstAvailableUpstream(context.Background(), firstArgs)
	var familyHold *FamilyLockHoldError
	if !errorsAs(err, &familyHold) || familyHold.FamilyID != "fam_locked" {
		t.Fatalf("首次调用应锁死 fam_locked: %v", err)
	}

	// 同一请求的第二次引擎调用：候选只剩其他族，仍必须拒绝跨族。
	secondArgs := fastDispatchArgs(t, req, []AccountCandidate{accounts[1]})
	secondArgs.RequestCoordination.FamilyLockFamilyID = firstArgs.RequestCoordination.FamilyLockFamilyID
	secondArgs.RequestCoordination.FamilyLockAccountID = firstArgs.RequestCoordination.FamilyLockAccountID
	_, err = engine.FetchFirstAvailableUpstream(context.Background(), secondArgs)
	if !errorsAs(err, &familyHold) {
		t.Fatalf("重入后仍应返回 FamilyLockHoldError, got %v", err)
	}
	if familyHold.FamilyID != "fam_locked" || familyHold.AccountID != "a-1" {
		t.Fatalf("重入后锁死族漂移: %+v", familyHold)
	}
	if hits := a2Hits.Load(); hits != 0 {
		t.Fatalf("重入后其他族 a-2 命中 = %d，族级锁死必须跨引擎重试保持", hits)
	}
	if secondArgs.RequestCoordination.FamilyLockFamilyID != "fam_locked" {
		t.Fatalf("请求级锁死边界未写回 coordination: %q", secondArgs.RequestCoordination.FamilyLockFamilyID)
	}
}
