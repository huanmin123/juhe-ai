package accountsbalance

// 余额身份摘要的有效池目标解析单测（代理池设计 §5.2/§10.3）：授权实例只认
// source 池（source 存在时实例自身池不参与；source 无池=直连），普通账户取
// 自身池；无池绑定=直连。LoadBalanceInputDigests 的 SQL 取列与 J2 直读
// reader 同列语义，绑定判定集中在 effectiveBalanceProxyPool 纯函数（PG 面
// E2E 由 accounts 门面 list_balance_snapshot_test.go 与池用例共同回归）。

import "testing"

func TestEffectiveBalanceProxyPool(t *testing.T) {
	cases := []struct {
		name            string
		ownPool         string
		sourceAccountID string
		sourcePool      string
		want            string
	}{
		{name: "无绑定直连"},
		{name: "普通账户自身池绑定", ownPool: "pool-1", want: "pool-1"},
		{name: "普通账户自身池去空白", ownPool: " pool-1 ", want: "pool-1"},
		{
			name:            "实例 source 池覆盖（实例自身池不参与）",
			ownPool:         "own-pool",
			sourceAccountID: "src-1",
			sourcePool:      "src-pool",
			want:            "src-pool",
		},
		{
			name:            "实例 source 无池=直连（不回落实例自身池）",
			ownPool:         "own-pool",
			sourceAccountID: "src-1",
			sourcePool:      "",
			want:            "",
		},
		{
			name:            "无 source account 时 source 池不参与",
			ownPool:         "own-pool",
			sourceAccountID: "   ",
			sourcePool:      "stale-pool",
			want:            "own-pool",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := effectiveBalanceProxyPool(testCase.ownPool, testCase.sourceAccountID, testCase.sourcePool); got != testCase.want {
				t.Fatalf("effective pool = %q, want %q", got, testCase.want)
			}
		})
	}
}
