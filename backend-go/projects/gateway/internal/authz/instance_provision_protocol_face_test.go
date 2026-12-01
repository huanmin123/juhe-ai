// revision 41 账户协议单选：授权实例协议面继承——插入臂携带源账户
// protocol_face，软删除恢复臂把实例面同步回源当前面。协议面与能力域同为
// 源账户继承事实（实例不独立赋值），一个账户恰好一个协议。
package authz

import (
	"context"
	"testing"
	"time"
)

func TestProvisionInstanceInheritsSourceProtocolFaceOnInsert(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedProvisionSource(t, "acc-src-responses", "owner", "Responses 账户", "gpt")
	if _, err := f.db.Exec(`UPDATE accounts SET protocol_face = 'responses' WHERE id = 'acc-src-responses'`); err != nil {
		t.Fatal(err)
	}
	f.seedGranteeGroup(t, "grp-target", "grantee", "gpt", 1, 0)

	f.claimAccountOffer(t, "acc-src-responses", "grantee", "grp-target")

	row := f.provisionInstanceByAuthorization(t, "acc-src-responses", "grantee")
	if row.protocolFace != "responses" {
		t.Fatalf("插入臂实例协议面应继承源面 responses，got %q", row.protocolFace)
	}
}

func TestProvisionRestoresInstanceProtocolFaceFromSource(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedProvisionSource(t, "acc-src-messages", "owner", "Messages 账户", "anthropic")
	if _, err := f.db.Exec(`UPDATE accounts SET protocol_face = 'messages' WHERE id = 'acc-src-messages'`); err != nil {
		t.Fatal(err)
	}
	f.seedGranteeGroup(t, "grp-target", "grantee", "gpt", 1, 0)

	grantID := f.claimAccountOffer(t, "acc-src-messages", "grantee", "grp-target")
	first := f.provisionInstanceByAuthorization(t, "acc-src-messages", "grantee")
	if first.protocolFace != "messages" {
		t.Fatalf("插入臂实例协议面应继承源面 messages，got %q", first.protocolFace)
	}

	// 实例软删除 + 陈旧面（模拟恢复前实例面残留）：恢复臂必须把实例面同步
	// 回源当前面，而不是保留陈旧值。
	if _, err := f.db.Exec(fixtureBind(`UPDATE accounts SET deleted_at = '2026-02-01T00:00:00Z', deleted_by = 'owner',
		protocol_face = 'chat_completions', status = 'disabled' WHERE id = ?`), first.id); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RevokeOffer(context.Background(), grantID, "owner", false,
		f.now.UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	f.claimAccountOffer(t, "acc-src-messages", "grantee", "grp-target")

	restored := f.provisionInstanceByAuthorization(t, "acc-src-messages", "grantee")
	if restored.id != first.id {
		t.Fatalf("恢复臂应复用软删除行: %q vs %q", restored.id, first.id)
	}
	if restored.protocolFace != "messages" {
		t.Fatalf("恢复臂实例协议面应同步源面 messages，got %q", restored.protocolFace)
	}
}
