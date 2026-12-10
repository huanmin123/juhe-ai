package proberepo

import (
	"context"
	"fmt"
)

// EnsureSchema 已随账户多 key 退役删除（2026-12-10）：原幂等创建探针族辅助表
// account_api_key_runtime_states（key 级冷却复测运行态），该表由 schema rev46
// 破坏相 DROP（设计 §5.7/§7.3），探针族不再建表也不再读写。组合根装配不再
// 调用本方法。

// ValidateCoreTables 校验探针族依赖的核心业务表存在（不代建）。连接面/模型
// 目录表（account_connections/account_endpoint_modes/models/
// account_supported_models）属 canonical 业务表（maintenance schema 所有，
// fresh DDL 恒存在），不进本装配门禁：门禁扩面会把窄表冷启动形态（statsverify
// 布局）的探针族装配整体降级，改变既有接线契约；表缺失时读侧查询显式报错。
func (s *Store) ValidateCoreTables(ctx context.Context) error {
	tables := []string{"accounts", "groups", "group_accounts", "resource_authorizations"}
	for _, table := range tables {
		query := "SELECT COUNT(*) FROM " + s.table(table) + " WHERE 1 = 0"
		var count int
		if err := s.db.QueryRowContext(ctx, s.bind(query)).Scan(&count); err != nil {
			return fmt.Errorf("业务库缺少核心表 %s: %w", table, err)
		}
	}
	return nil
}
