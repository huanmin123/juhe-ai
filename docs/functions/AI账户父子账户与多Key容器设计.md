# AI 账户父子账户一期设计（父容器 + 子账户管理）

## 文档状态

- **设计定稿（2026-12-12），一期实施依据。** 依据 2026-12-11 至 2026-12-12 用户裁决：父账户是无 API Key 的容器/汇总行；子账户是普通单 Key 账户；创建复用现有批量多账户创建；父账户**永远不进入调度候选**，不做“先父后子”的二级调度。
- 本文替代 2026-12-11 的父持 Key 提案。旧提案中“父账户持第 1 把 Key”“父账户参与派发”“`family_order` 族内顺序”全部作废，不再作为后续备选。
- 本文只覆盖一期：创建、列表父行、子账户管理子页面、父编辑、父删除、父行族级操作（含整族迁移），以及父行参与的批量编辑/导出/启停/删除。父账户进入调度、父级限频总闸、族授权、族克隆、公开面 `my-accounts` 族管理均不在本期；父行批量操作按 §0 的 2026-12-13 口径执行。
- 二期不是“把父账户加进候选池”，而是另立需求；任何后续提案不得恢复父→子二级调度，否则会破坏现有账户调度链，直接拒绝。

## 0. 2026-12-13 补充裁决（覆盖旧口径）

以下为 2026-12-13 用户逐项确认的最终口径；与本文其他章节冲突时以本节为准，实现、验收和复审按本节回正：

1. **共享配置事实源**：父表保存 canonical `shared_config` JSON（仅 `shared` 对象）；`base_url`、`group_id`、`account_expires_at`、`provider_code`、`protocol_family`、`connection_preset_code`、`capability_domain` 保存为父表顶层列。父读面/父编辑不依赖“代表子账户”；父保存在同一族事务内 fan-out 到全部子账户。
2. **六域范围**：P2 直接做 chat / embedding / rerank / video / audio / image 六域完整契约。统一归属：连接/协议/模型/策略与模型/代理池/标签/时间计划/探测/错误与响应规则归父；Key、状态、优先级/并发/RPM、锁死、余额查询、说明归子。域不适用字段不展示、不提供编辑入口；`shared` 整包覆盖语义下按 canonical 现值回传，五域协议键保持空值（见 §13.4）。
3. **导出/导入顺序**：v5 先于族创建上线。v5 用嵌套 `families[].members[]`；导入逐族事务，族或成员任一冲突该族整体失败，其他族继续。父行可勾选导出整族，混选生成同时含 `families[]` 与 `accounts[]` 的 v5 文件。
4. **授权**：族账户（父容器和子账户）整体不进入授权域，只有普通独立账户可授权；授权创建/变更/领取端点对父/子 ID 一律拒绝。族删除不设“拒绝授权”或“撤销授权”分支。
5. **父行展示与聚合**：父行显示父层共享值（到期、代理池、标签、时间计划），不再用 `—` 掩盖已配置字段；RPM 任一子账户 `rpmLimit=0` 时父行显示「不限」；`availableCount` 按有效可调度子账户数，`statusCounts` 按有效状态计数。
6. **父行批量能力**：父行可勾选参与批量编辑、批量导出、批量启停和批量删除。批量编辑支持共享配置覆盖、族级调度（族档位/族级特权/族级锁死）、整族启停与整族删除、整族导出；父子混选时按字段分别作用，并发/RPM/子账户优先级/Key/说明等父不支持字段只作用于普通账户，结果按成功/跳过汇总。父批量编辑走族级批量端点，不复用 `accounts/batch-update` 直写父 ID。
7. **最后成员删除**：普通 `DELETE /accounts/{child}` 在事务内发现是最后一个成员时，同事务软删父容器并返回 `familyDeleted/familyId`；不允许留下空父容器。
8. **族级锁死**：请求已派发到锁死族后，族内无可用子账户时失败闭合，不跨族、不回退到独立账户；若整族在候选阶段就没有可调度子账户（全部停用/不可调度），该族不产生候选，其他族正常承接（锁死不是候选闸门）。
9. **分组**：父创建/编辑必须选分组（与普通账户一致）；分组物理删除后父行可变为未分组，父编辑保存时要求重新选组，不额外阻止分组删除。
10. **父改名**：子账户内部编号名不随父改名变化，仅用于唯一约束、审计和排障；父改名必须校验同 owner 未删除账户名与族名冲突。

## 1. 背景与目标

### 1.1 背景

账户内多 Key 池已于 2026-12-10 全链路退役，凭证收口为单 Key。多 Key 用户仍需要一个入口管理多把 Key，但不接受旧机制的两级调度、Key 级状态和池游标。

本期用**父容器 + 子账户**承接管理体验：

- 父账户只做身份、汇总和编辑入口，不持 Key、不探活、不直连上游；
- 子账户是普通 `accounts` 行，各自持 Key，继续走现有账户调度；
- 创建直接复用现有批量多账户创建；创建表单不提供账户关系选择，多 Key 提交确认时由用户选择“多账户”或“父子账户”。
- 父账户有族档位（`family_tier`），子账户优先级只在本族内排序；父账户仍不进入调度候选。

### 1.2 一期目标

1. 多 Key 创建确认时可以选择创建父子账户；独立多账户创建行为不变；单 Key 直接创建普通账户，不出现关系选择。
2. 父账户可设置族档位，族档位决定族与族之间的先后；子账户优先级只在族内排序。
3. 主列表只显示父账户行；父行名称保持单行，成员数只在状态列 `N/M 可用` 中呈现，不重复描述。
4. 父行展示成员数、聚合状态、并发/RPM/用量合计、分组和 Base URL。
5. 父账户只是容器：父编辑只修改父层共享配置并 fan-out 到全部子账户；子账户的 Key、并发、RPM、优先级、状态等专属字段由子账户按普通账户独立管理，不在父编辑中修改。
6. 父行“成员”入口进入子账户管理子页面；子页面复用主账户列表的列、操作和普通账户编辑/删除/测试链路，不另造只读成员表。2026-12-12 用户裁决：成员页右上角提供“添加账户”，只填写 API Key 与调度参数；子账户不提供克隆、不展示可编辑名称，成员页首列显示 Key 掩码（`sk-2dedf...50a84061`）。
7. 父删除软删父记录和全部子账户，不留下活子账户；子账户最少保留一个，删除最后一个子账户时父账户一并删除（删除前必须提示）。
8. 子账户继续使用现有账户调度链路；候选 SQL、派发重排、热质量排序、同层探索的算法不变，但 tier 键统一投影为族级复合键（§9），避免质量/容量重排跨族层。
9. 父子账户是通用账户能力，六个能力域都支持；域内共享字段按该域账户表单的父层/专属划分复用，不把父子关系限定在对话域。

### 1.3 非目标（一期明确不做）

- 父账户不进入候选池，不做父→子路由、族内轮询、族内权重、族级重试。
- 不做父级共享并发/RPM 总闸；父行只显示子账户求和。
- 不做父级健康检查、余额、冷却、熔断、质量隔离、运行态状态机。
- **不提供族授权**（2026-12-12 用户裁决）：父容器和子账户都不参与授权来源/实例候选，父层不提供授权入口，也不做“父发起、子账户 fan-out”的批量授权。现有授权是账户粒度（`resource_authorization_sources` 指向来源账户，领取时创建 `accounts` 授权实例并绑定接收方分组），父容器不是 `accounts` 行，不能直接作为来源；未来如确需“父作为授权单元”，必须另立项目重新设计，不在父子账户分期中实施。
- 不做族克隆；子账户也不提供克隆（2026-12-12 用户裁决）。
- 公开面 `/my-accounts` 不返回父行、不提供族级管理（族级操作仅管理面 `/account-families`）；本人范围的子账户读取/新增与父行批量编辑按接口契约走 `/my-account-families/{id}/members` 与 `/my-account-families/batch-update` 镜像。
- 不做父子账户的自动合并、reparent、把已有独立账户挂到父账户下。
- 不做族级备注、族级标签独立表、族级排序字段；父行共享字段直接读父表 canonical `shared_config`，不从子账户读取或汇总。
- 父子关系导入导出按 §10.4 的嵌套结构设计，协议升级到 v5 并随导入事务落地；P1 前端不先写 v5 文件，避免与当前 v4 后端契约冲突。

## 2. 术语与硬边界

| 术语 | 定义 |
| --- | --- |
| 父账户 / 族容器 | `account_families` 表中的一行；无 API Key、无 `accounts` 行、无健康检查/余额/运行态；是列表行和编辑入口。 |
| 子账户 | `accounts.family_id = 父.id` 的普通单 Key 账户；有完整账户能力，继续走现有调度。 |
| 父基线 | 父编辑提交的父层共享配置；保存时 fan-out 到全部子账户。子账户不能独立修改这些字段。 |
| 族档位 | `account_families.family_tier`：族级排序键，越小越靠前；子账户 `priority` 只在本族内排序。独立账户视作“档位 = 自身 priority、族内序号 = 0”的单账户族。 |
| 子覆盖 | 子账户作为普通账户拥有的 Key、并发、RPM、优先级、状态等专属字段；由子账户自己的普通账户编辑入口维护，父编辑不管理。 |
| 父行 | 主列表中由父容器 + 子账户聚合出来的展示行，不是 `accounts` 行。 |

**硬边界（永久）：**

- 父账户永远不是调度候选，不进入 `group_accounts` 候选查询，不参与 `orderChainCandidateRowsForDispatch`、`applyHotQualityOrder` 或同层探索。
- 请求永远由现有账户级调度直接命中某个子账户；不存在“先选父、再选子”的第二层循环。
- 父级并发/RPM 是展示求和，不是准入闸门；任何请求只占子账户自己的并发/RPM。
- 这条边界不因后续需求改变；需要族级调度时必须另立项目并证明不破坏现有调度链。

## 3. 总体结构

```text
分组
 └─ 候选池（现有账户调度）
     ├─ 普通独立账户（accounts.family_id IS NULL）
     └─ 子账户（accounts.family_id = 父.id）
          ↑
       父容器（account_families，列表/编辑入口，不在候选池）

主列表
 ├─ 普通独立账户行
 └─ 父账户行（由子账户聚合；操作：成员、编辑、删除）
```

- 子账户在数据层仍绑定分组（`group_accounts`），否则现有调度器看不到它们；UI 不展示子账户分组列。
- 父容器不在 `group_accounts` 中，不参与候选；父行的分组字段只用于列表展示和筛选。
- 父容器和子账户的 Base URL/分组/共享配置保持同值，由父编辑 fan-out 维护；子账户 Base URL 不接受独立修改。

## 4. 数据模型

### 4.1 `account_families`

```sql
CREATE TABLE account_families (
  id                text PRIMARY KEY,
  system_account_id text NOT NULL,
  name              text NOT NULL,
  base_url          text NOT NULL,
  group_id          text,
  account_expires_at text,
  provider_code     text NOT NULL,
  protocol_family   text NOT NULL,
  connection_preset_code text,
  capability_domain text NOT NULL DEFAULT 'chat' CHECK (capability_domain IN ('chat','video','audio','image','embedding','rerank')),
  -- canonical 父层共享配置（仅 shared 对象；不含连接身份/能力域/Base URL/分组/到期）
  shared_config     text NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(shared_config::jsonb) = 'object'),
  family_tier       integer NOT NULL DEFAULT 0 CHECK (family_tier >= 0),
  super_priority_enabled boolean NOT NULL DEFAULT false,
  fallback_enabled  boolean NOT NULL DEFAULT false,
  lock_enabled      boolean NOT NULL DEFAULT false,
  config_revision   integer NOT NULL DEFAULT 1,
  created_at        text NOT NULL,
  updated_at        text NOT NULL,
  deleted_at        text,
  FOREIGN KEY (system_account_id) REFERENCES system_accounts(id),
  FOREIGN KEY (group_id) REFERENCES groups(id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX idx_account_families_owner_name_unique_lower
  ON account_families(system_account_id, lower(name))
  WHERE deleted_at IS NULL;
```

约束：

1. `name` 在 owner 内未删除族中唯一；创建**和改名**都同时检查不与同 owner 的未删除账户名冲突，避免父名与子账户名/独立账户名混淆。
2. `base_url` 必填；父编辑修改时 fan-out 到全部子账户的 Base URL。`provider_code` / `protocol_family` / `connection_preset_code` / `capability_domain` 是创建时确定的连接身份与能力域，父编辑只读，不因改名或共享配置保存而变化；`capability_domain` 由父表顶层列承载，是父读面/列表域筛选的事实源（不从代表子账户读取）。
3. `group_id` 表单必选（与普通账户一致），DB 保留可空以兼容分组物理删除：删除分组时 `ON DELETE SET NULL`，父行变为未分组，父编辑保存时要求重新选组；子账户的 `group_accounts` 由现有分组删除级联清掉。
4. `account_expires_at` 是父层共享字段，父编辑修改时 fan-out 到全部子账户。
5. `shared_config` 是父层共享配置的 canonical JSON（仅 §7.1 的 `shared` 对象，不含连接身份/能力域/Base URL/分组/到期）；父编辑整包覆盖并 fan-out，父读面/父编辑不再从代表子账户读取。列上带 `CHECK (jsonb_typeof(shared_config::jsonb) = 'object')`（与 `models` 表同款先例）：只接受 JSON 对象，非法 JSON 由写面归一化为 400，数据库兜底拒绝非对象。`shared` 整包覆盖不得改变 `provider_code` / `protocol_family` / `connection_preset_code` / `capability_domain`：这些字段不在 shared 白名单内，出现即 400；缺失不覆盖顶层列。
6. 父容器和子账户都不进入授权域，不产生 `resource_authorization_*` 关系；只有普通独立账户可授权。
7. `config_revision` 用于父编辑 CAS，不参与调度。
8. `family_tier` 是族级排序键，整数、默认 0、越小越靠前；父编辑更新只写父表，不 fan-out 到子账户。独立账户没有本字段，按“档位 = 自身 priority、族内序号 = 0”参与同一复合排序。
9. `super_priority_enabled` / `fallback_enabled` 是族级调度特权，作用父层级：整族参与候选分层；两者互斥（`CHECK (NOT (super_priority_enabled AND fallback_enabled))`）。它们不写子账户现有 `accounts.super_priority_enabled` / `accounts.fallback_enabled`；子账户自己的特权只在该族兄弟之间排序。
10. `lock_enabled` 是族级锁死开关：开启后请求只在族内子账户之间切换，不切出该族；族内无可用子账户时失败闭合，不跨族回退（该约束作用于已进入该族的请求；若整族在候选阶段无可用子账户，则该族不产生候选，由其他族正常承接，锁死不是候选闸门）；不写子账户锁死状态，子账户自己的锁死仍独立生效且更强。
11. 父容器没有 `status`、`credentials_encrypted`、`account_connections`、健康检查、余额或运行态列；这些只存在于子账户。

### 4.2 `accounts.family_id`

```sql
ALTER TABLE accounts ADD COLUMN family_id text;
CREATE INDEX idx_accounts_family_id ON accounts(family_id)
  WHERE family_id IS NOT NULL;
ALTER TABLE accounts ADD CONSTRAINT accounts_family_id_fk
  FOREIGN KEY (family_id) REFERENCES account_families(id) ON DELETE RESTRICT;
```

约束：

1. `family_id` 为空 = 普通独立账户，行为完全不变。
2. 子账户必须 `family_id` 非空；不允许嵌套（子账户不能再成为父容器）。
3. 父子必须属于同一 `system_account_id`；创建/编辑事务内校验。
4. 父删除同时软删父容器与子账户。jobs 到期清除子账户敏感数据并解除族关联，最后仅删除没有引用的已软删父容器。
5. 不新增 `family_order`、`parent_account_id`、`family_sort_key`；成员展示顺序按 `created_at`、`name` 稳定排序，子账户优先级用现有 `accounts.priority`，族级顺序用 `account_families.family_tier`。

### 4.3 共享配置与子账户副本

- 子账户仍是完整 `accounts` 行：拥有 `account_connections`、`account_supported_models`、`account_entry_mappings`、`account_tags`、代理池绑定、到期、时间计划、错误策略、探测开关等。
- 父创建时把批量表单的共享配置复制给每个子账户；父编辑共享字段时在同一族事务内 fan-out 到全部子账户。
- 父表是共享配置的 canonical 事实源：`shared_config` 存 §7.1 的 `shared` 对象，`base_url/group_id/account_expires_at/provider_code/protocol_family/connection_preset_code/capability_domain` 存顶层列。父详情、父编辑、父行展示都读父表，不再从代表子账户取值；子账户持有副本用于调度。
- 子账户 Base URL/分组/到期/共享配置只读；API/store 层拒绝子账户独立修改父基线字段。父编辑变更时，全部子账户副本一起更新；后台探测开启时按现有连接变更语义进入 `pending_test`。
- 子账户共享字段出现漂移（外部脚本/旧二进制）时，以父表 canonical 值为准；父编辑保存会覆盖全部子账户副本，恢复一致。父读面不因漂移而改变。

### 4.4 规模与命名

- 一个族 1..20 个子账户，复用 `AccountBatchCreateLimit = 20`（`backend-go/projects/gateway/internal/accounts/batch_create.go:19`）。
- 子账户名称复用现有批量编号：`<父名称>-1` … `<父名称>-N`（`batchCreateNumberedNames`，`batch_create.go:131-155`）。
- 父名称是 `<父名称>`；创建时先校验父名不与该 owner 的未删除账户名冲突，再校验全部子账户编号名；父改名时同样校验账户名/族名冲突。
- 子账户名称在 UI 中隐藏，只用于唯一约束、审计和排障；父名称是列表展示名。父改名不重命名子账户，子账户保留创建时的 `<旧父名>-N` 内部名。
- 族按子账户数计入 owner 的 AI 账户创建上限（默认 100，0 不限）；父容器不额外占额。

## 5. 创建

### 5.1 复用现有批量创建

现有 `POST /accounts/batch`（`backend-go/projects/gateway/internal/accounts/routes.go:88`）增加可选字段：

```json
{
  "relationMode": "independent",
  "apiKeys": ["sk-a", "sk-b"],
  "...现有创建表单字段...": "..."
}
```

- `relationMode` 缺省或 `"independent"`：完全保持现有行为，创建 N 个互不归属的独立账户。
- `relationMode = "family"`：创建 1 个父容器 + N 个子账户；`apiKeys` 全部属于子账户，父账户不持 Key。五域账户的请求体显式携带 `protocols` / `testProtocol` 时返回 400「非对话域父账户共享配置不支持支持协议/检查协议」，父表 canonical 不落协议字段（协议由能力域决定）。
- `apiKeys` 长度 1..20；1 个 Key 也允许创建单子账户族，方便后续扩展。
- 前端创建表单不展示“账户关系”。点击创建时：单 Key 直接创建普通账户；识别到 ≥2 把 Key 时，确认框先让用户选择“多账户”或“父子账户”，确认后按对应 `relationMode` 提交。
- 复用现有 Key trim/去重、逐把校验、编号命名、重名预检、额度校验和整批事务；独立模式代码路径不变。

### 5.2 父子模式事务

在同一事务内：

1. 校验 owner 的 AI 账户创建上限：本次新增 N 个子账户；父容器不占额。
2. 生成父名称：请求 `name`（或显式 `familyName`，若后续需要）；校验父名不与同 owner 未删除账户名冲突，也不与现有族名冲突。
3. 用现有 `batchCreateNumberedNames(name, N)` 生成子账户名，并做批量重名预检。
4. 插入 `account_families` 行：owner、父名、Base URL、分组、到期、连接身份、canonical `shared_config`、`family_tier`（创建默认 0）、族级特权/族级锁死默认关闭、`config_revision = 1`。
5. 逐个调用现有账户创建内核创建子账户：父层共享配置副本 + 各自 Key + 编号名 + `family_id = 父 ID` + 子账户分组绑定 + Base URL 副本。
6. 任一子账户失败整批回滚；不留下父容器或部分子账户。
7. 响应返回父摘要（id/name/baseUrl/groupId/configRevision/memberCount）和子账户摘要（id/name/status/configRevision）。

### 5.3 创建后成员变更

- 成员页右上角“添加账户”向已有父账户追加子账户（2026-12-12 用户裁决）：只填写 API Key、优先级、并发上限、每分钟请求上限；连接、模型、分组、代理池、标签、时间计划、错误/响应规则、策略与模型等共享配置从父层整包继承，不在添加表单里重复填写。
- 新子账户内部名称按 `父名-序号` 自动生成但不展示；成员页、移动端和子账户编辑标题统一显示 Key 掩码（首 8 位 + `...` + 末 8 位，与「我的 API Key」同口径），用户按 Key 区分兄弟账户。
- 后台自动探测开启时新子账户进入 `pending_test`，关闭时直接可调度；添加动作与父层配置修订号同事务推进，单族最多 20 个子账户，同族重复 Key 拒绝。
- 新增成员与子账户换 Key 在同一父行锁下按凭据指纹判重，换 Key 排除自身，均忽略软删除成员。冲突时整笔回滚。普通子账户编辑禁止提交 `baseUrl` 或在 `credentials`、`credentialsPatch` 内携带 `base_url`（含 null）。公开接口仅提交请求指定的连接字段，换 Key 和版本冲突重试不回写已读地址。
- 子账户删除走普通账户删除入口；删除后父行成员数/聚合刷新。**最少保留一个子账户**：普通 `DELETE /accounts/{child}` 在事务内锁定父行并发现是最后一个成员时，同事务软删父容器并返回 `familyDeleted/familyId`；前端确认框仍先提示“父账户也会一并删除”。任何客户端走普通删除都不得留下空父容器。
- 父编辑不新增、移除或修改子账户专属字段；子账户 Key、并发、RPM、优先级、状态由子账户自己的普通账户编辑入口维护。
- 子账户不提供克隆入口；克隆语义不适用于父子账户（2026-12-12 用户裁决）。需要新增 Key 时走“添加账户”，需要独立账户时走普通创建。

## 6. 创建后的读面

### 6.1 主列表

`GET /accounts` 返回统一行集：

- 普通独立账户行：`rowType = "account"`，行为与现有完全一致；
- 父账户行：`rowType = "family"`，来自 `account_families`，子账户不单独返回；
- 子账户不出现在主列表、options、导入/授权/克隆/批量/流量迁移候选里，只能通过族成员端点读取。

父行字段：

```json
{
  "rowType": "family",
  "id": "fam_x",
  "name": "生产账号",
  "memberCount": 3,
  "status": "active",
  "availableCount": 2,
  "statusCounts": {
    "active": 2,
    "temporaryUnavailable": 1,
    "error": 0,
    "disabled": 0
  },
  "concurrencyLimit": 30,
  "currentConcurrency": 12,
  "rpmLimit": 180,
  "rpmCurrent": 60,
  "todayUsage": { "...": "现有今日用量形状" },
  "lastUsedAt": "2026-12-12T...",
  "groupId": "grp_x",
  "groupName": "默认分组",
  "baseUrl": "https://api.example.com",
  "configRevision": 3,
  "createdAt": "...",
  "updatedAt": "..."
}
```

聚合口径：

- `memberCount`：未删除子账户数；
- `status`：子账户基础有效状态的最优档；任一 `active` → `active`，否则按现有 `statusRankSQL` 取最优；
- `availableCount`：按有效可调度子账户数（含时间计划、到期、冷却等运行态闸门后的 `schedulable`），不是简单 `status=active` 计数；
- `statusCounts`：按有效状态计数，时间计划外/冷却等状态需有明确归档，不静默并入 `active`；
- 父行筛选与状态排序取同一时刻的成员最优有效状态。正常（含非时间段）、临时不可用、限流、待检查、质量隔离、异常、停用依次排列。限流和质量隔离在父行展示及状态计数中仍归入临时不可用。“可调度”要求至少一个正常且未人工禁调的成员，全部在时段外时仍显示非时间段，可用数为 0。“冷却”只命中最优状态为临时不可用或限流的父行。“不可调度”命中最优状态为待检查、质量隔离、异常或停用的父行。
- 状态筛选既可按最优状态精确命中限流、质量隔离，也保留按“临时不可用”展示桶命中两者的行为。混排时独立账户使用与 SQL 排序相同的有效状态和列表请求时刻，已到期账户按停用排序，已结束的冷却不再影响排序。
- 父行与独立账户、授权实例混排时，账户优先级取分组绑定的 `local_priority`，为空时取账户值。超级优先与降级备用分别按绑定值和账户值取逻辑或。到期时间为空的行升序排末尾、降序排开头，最近使用时间为空的行双向排末尾。空值相同时继续比较后续排序字段，再按创建时间和 ID 升序分页。
- 并发/用量：子账户求和；RPM 上限任一子账户为 `0`（不限制）时父行显示「不限」，否则显示有限值合计；`currentConcurrency`/`rpmCurrent` 是求和展示，不是父级准入；
- `lastUsedAt`：子账户最大值；
- 父行没有自己的 `status`/并发/RPM 运行态，没有余额字段。
- 代理池绑定投影（T358 随 2026-12-18 关系反转收敛）：父行按 canonical `shared_config` 的 `proxyPoolId` 回显 `proxyTargetType="pool"` 与 `proxyPoolId`；池名、启用态由 `proxy_pools` 按绑定 ID JOIN 回显 `proxyPoolName` / `proxyPoolEnabled`（`omitempty`；绑定指向已删除池时名称与启用态整组缺席、ID 保留）。直接代理字段 `proxyProfileId` 与 `proxyTargetType="profile"` 投影已退役。前端族行打开父编辑前用这些字段回填代理池标签缓存，冷会话下父编辑代理池字段直接显示池名、列表父行代理列显示池名。

一期列表筛选/排序：

- 支持名称、分组、状态的基础筛选；状态使用父行聚合状态；
- 并发/RPM/用量排序使用父行聚合值；
- 不做运行态 overlay、不做族级运行态阻塞数、不做复杂 family-aware SQL 下推；这些放 1.1；
- 分页查询与计数使用同一行集口径，避免父行/独立账户混排时数量不一致。

### 6.2 子账户管理子页面

父行“成员”操作进入子账户管理子页面，不再使用只读成员弹窗：

- 子页面复用主账户列表的列、排序、行操作和移动端卡片；不另造只读成员表。
- `GET /account-families/{id}/members` 返回与 `GET /accounts` 相同的 `AccountListItem` 行形状（含状态、限频、用量、标签、代理池、分组、到期等普通账户字段），每行另带 `familyId`（父容器 ID）与只读 `apiKeyPreview`（首 8 位 + `...` + 末 8 位）；前端据此识别子账户形态（子账户编辑里父基线字段只读，专属字段保持可编辑）；按 `created_at`、`name` 稳定排序；最多 20 条，不分页。
- 子页面首列标题为「API Key」，单元格显示 `apiKeyPreview`，不显示内部名称；移动端卡片名称位置同样显示 Key 掩码（2026-12-12 用户裁决）。
- 子页面行操作与普通账户一致，但不提供克隆：编辑打开现有账户编辑弹窗（父基线字段只读、专属字段可编辑）；删除走普通账户删除；测试/启停/限频/优先级等按普通账户能力执行。分组与标签属于父基线，在子账户编辑中只读，子账户行不提供“绑定分组”入口（§13.3）。
- 子页面右上角提供“添加账户”：只填写 API Key、优先级、并发上限、每分钟请求上限；共享配置由父层继承（§5.3）。
- 子页面不提供行选择（多选列）：子账户不参与批量动作（§10.1），表格不出选择列，移动端卡片也不出选择框（2026-12-12 用户裁决）。
- 父基线字段（Base URL、分组、父层共享配置、策略与模型）在子账户编辑中只读，避免绕过父基线；子账户专属字段（Key、状态、优先级/并发/RPM/特权、锁死配置、余额查询配置、说明等）保持可编辑（2026-12-12 用户裁决：子账户能配置的字段不禁用，调度参数等属于各子账户自己；策略与模型由父统一）。
- 子页面顶部展示父账户名称、聚合状态 `N/M 可用` 和返回入口；不重复展示成员数文本。
- 子账户删除后父行成员数/聚合刷新；删除最后一个子账户时父账户一并删除（§5.3），不存在空父容器。

### 6.3 父行操作

一期父行提供：

- **成员**：进入子账户管理子页面；
- **编辑**：打开父编辑表单；
- **删除**：在“更多”菜单内，软删父容器 + 全部子账户；
- **更多**：整族超级优先/整族降级备用（族级特权）、迁移整族流量、族级锁死、停用/启用整族，具体边界见 §13.5。特供、清理运行状态、人工隔离只在子账户层级提供，父行不提供。

父行操作分两类：族级特权与族级锁死只写父表；迁移、启停是覆盖全部子账户的批量动作。父容器仍不是调度候选，不提供父测试、父强制激活等伪装成父级运行态的动作。

## 7. 父编辑

### 7.1 读取编辑上下文

`GET /account-families/{id}` 返回：

- 父字段：`id`、`name`、`baseUrl`、`groupId`、`accountExpiresAt`、`providerCode`、`protocolFamily`、`connectionPresetCode`、`capabilityDomain`、`familyTier`、`superPriorityEnabled`、`fallbackEnabled`、`lockEnabled`、`configRevision`、`memberCount`；
- 共享配置 `shared`：直接读取父表 canonical `shared_config`，字段名与账户保存载荷的同名字段一致，整包返回；不再从代表子账户读取。后端按 `omitempty` 序列化：空集合、空串、缺省 true 的探测开关可能缺席，读取方按缺省补齐（空集合/空串为空，探测开关缺省 true），不得把缺键当作待清空字段：
  - 连接身份（只读，用于前端解析协议候选与模型目录）：`providerCode`、`protocolFamily`、`connectionPresetCode`、`capabilityDomain`（父表顶层列，不属于 `shared_config`）；
  - 代理池绑定名称投影（只读，T358 随 2026-12-18 关系反转收敛）：`proxyPoolName`（canonical 本体只保留绑定 ID `proxyPoolId`；名称由 `proxy_pools` 按绑定 ID JOIN 取得，绑定池已删除时缺席；不进 PATCH，保存载荷仍只提交 `proxyPoolId`）。已退役的直接代理投影 `proxyProfileName/Type/Enabled` 不再返回；
  - `protocols`、`testProtocol`、`supportedModels`、`healthCheckModel`、`proxyPoolId`、`tags`、`availabilitySchedule`、`temporaryUnavailableContinuousProbeEnabled`、`backgroundProbeEnabled`；其中 `protocols` / `testProtocol` 只属于对话域，五域由父表 `capabilityDomain` + `connection_preset_code` 唯一决定，canonical `shared_config` 中保持为空；
  - `modelMappings`（账号模型别名）与上游请求覆盖 `serviceTierOverride`、`reasoningEffortOverride`（账户里后两者序列化在 `credentials.service_tier_override` / `reasoning_effort_override`，父层用类型化字段承载）；2026-12-12 用户裁决：策略与模型由父账户统一维护，子账户编辑只读；
  - 错误与响应规则平铺为类型化字段 `errorPolicyRules`、`errorHandlingRuleOverrides`、`responseInspectionRules`（账户里这三项序列化在 `credentials` 内；父层不使用 `credentials` 容器，任何情况下不携带 `api_key`）；
- 到期 `accountExpiresAt` 是共享字段，保存在父表顶层列（随 Base URL、分组一起读写）；
- 不在一期父层共享范围内的账户字段：额度恢复策略、余额查询配置、锁死探活参数、客户端兼容性。这些字段创建时照常复制给每个子账户，之后由子账户各自维护，父编辑不展示；
- 不返回成员专属字段编辑列表；子账户列表由子页面通过 `GET /account-families/{id}/members` 读取。

### 7.2 更新

`PATCH /account-families/{id}`：

```json
{
  "expectedConfigRevision": 3,
  "name": "生产账号",
  "baseUrl": "https://api.example.com",
  "groupId": "grp_x",
  "familyTier": 2,
  "superPriorityEnabled": false,
  "fallbackEnabled": true,
  "lockEnabled": false,
  "shared": {
    "protocols": ["chat_completions", "responses"],
    "testProtocol": "chat_completions",
    "supportedModels": [{ "model": "gpt-4o", "matchMode": "exact" }],
    "healthCheckModel": "gpt-4o",
    "proxyPoolId": "pool_x",
    "tags": ["生产"],
    "availabilitySchedule": null,
    "temporaryUnavailableContinuousProbeEnabled": true,
    "backgroundProbeEnabled": true,
    "modelMappings": [],
    "serviceTierOverride": "priority",
    "reasoningEffortOverride": "high",
    "errorPolicyRules": [],
    "responseInspectionRules": []
  }
}
```

语义：

1. `expectedConfigRevision` 必填；与父容器当前 `config_revision` 比较，不一致返回 409 且不写任何行。
2. 本端点只接受父层字段和族级调度字段；请求体出现 `members` 或子账户专属字段（`apiKey`、子账户 `priority`/`concurrencyLimit`/`rpmLimit`/`status` 等）直接 400，提示“子账户专属字段请走普通账户编辑”。
3. 共享字段分两组，写父表 canonical 配置后 fan-out 到全部子账户：
   - 顶层字段：Base URL、分组、到期（均由父表直接保存）；
   - `shared` 对象（§7.1 的共享配置去掉连接身份）：支持协议、检查协议、支持模型、检查模型、代理池、标签、时间计划、探测开关、账号模型别名、上游请求覆盖、错误与响应规则。请求带 `shared` 时**整包覆盖父表 `shared_config`** 并 fan-out 到全部子账户（子账户共享字段漂移由此恢复一致）；不带表示保持。`shared` 内不校验连接身份：身份以父表当前值为准，请求体出现 `providerCode` / `protocolFamily` / `connectionPresetCode` / `credentials` / `apiKey` 直接 400。校验规则按能力域：对话域与账户保存同名（支持协议非空、检查协议 ∈ 支持协议）；五域 `protocols` / `testProtocol` 恒为空（由能力域唯一决定，出现非空值 400），支持模型与检查模型规则同账户保存（检查模型取自精确支持项）；代理池只接受 `proxyPoolId`，请求顶层或 `shared` 携带已退役 `proxyProfileId`（含 `null`）在未知字段报错前返回定制 400「账户仅支持绑定代理池（proxyPoolId），请先在代理池中配置成员」，模型别名按账户映射矩阵校验、标签与时间计划及两类规则按现有校验。
   顶层字段与 `shared` 都必须逐字段 diff：只有实际变化才写父表、fan-out 子账户并推进子账户修订号；同值保存不得推进任何子账户修订号，避免打开中的子账户编辑误报 CAS 冲突。
4. `familyTier` 只写父容器，必须是大于等于 0 的整数；不 fan-out，不改变子账户 `priority`。族间先比 `familyTier`，族内再比子账户 `priority`；独立账户按自身 `priority` 作为族档位参与同一排序。
5. `superPriorityEnabled` / `fallbackEnabled` 是族级特权，只写父容器，作用父层级（整族候选分层），两者互斥；不 fan-out，不改变子账户 `super_priority_enabled` / `fallback_enabled`。缺省字段表示保持父容器当前值，显式传 `true` 时另一项必须为 `false`。
6. `lockEnabled` 是族级锁死开关，只写父容器：开启后请求只在族内子账户之间切换，不写子账户锁死；解除只清父级开关。
7. 父名称只改父容器，不重命名子账户；子账户名称保持创建时的编号名；父改名必须校验同 owner 未删除账户名/族名冲突。
8. 父容器没有子账户时本端点返回 400「父账户没有子账户，无法编辑」（revision 冲突仍优先 409）；空父容器不是正常状态（最后成员删除会连带删父），前端同时禁用保存。
9. 共享字段变化按现有账户 patch 副作用处理（`backend-go/projects/gateway/internal/accounts/patch.go` 的 `connectionChanged`、`healthCheckRequired` 与后台探测开关同步臂）：
   - 连接类字段：Base URL、支持协议/检查协议（仅对话域）、代理池。连接类字段变化、后台探测开启且子账户未停用时，子账户进入 `pending_test`；前端保存前的提示触发条件与此一致（§13.4）；
   - 支持模型、检查模型变化只触发一次配置变更复检，不进入 `pending_test`，不影响调度；
   - 后台自动探测由开转关：全部子账户按手动模式归一化（`patch.go` 的 `backgroundProbeDisabling` 臂与 `backgroundProbeNormalizedStatus`）——`pending_test` → `active`，`temporary_unavailable` / `rate_limited` / `quality_isolated` → `error`，同时取消特供、解除锁死；由关转开只为 `active` 子账户安排一次即时健康检查，不改状态。
10. 事务锁序：父 `account_families` 行 `SELECT ... FOR UPDATE` → 子账户按 ID 升序 `FOR UPDATE`；复用现有 `retryAccountWriteTx` 处理 40P01/40001（`backend-go/projects/gateway/internal/accounts/write.go:409-429`）。
11. 任一子账户写入失败整批回滚；提交后统一执行缓存失效、探测投递、操作日志，不能逐个成员单独提交。
12. 父 `config_revision` 推进；子账户各自 `config_revision` 按现有 patch 语义推进；父修订号不参与调度，只用于编辑 CAS。

### 7.3 实现约束

- 不能循环调用 N 次现有单账户 `PATCH`（每次独立事务、提交后副作用），否则会出现部分成功和配置漂移。
- 必须复用/抽取现有账户 patch 的字段校验、写入段和提交后副作用；父族事务统一提交后执行失效/探测/日志。
- 子账户专属字段（Key、并发、RPM、优先级、状态等）走普通账户编辑/更新入口，不经过父编辑；store 层不得把子账户当作“只能由父编辑写入”。
- `familyTier` 和族级特权（`super_priority_enabled` / `fallback_enabled`）/ `lock_enabled` 只写父表，不新增或改写子账户标记列。
- 子账户修改父基线字段（Base URL、分组、父层共享配置）或 `family_id` 归属时，store 层拒绝并提示走父编辑；子账户删除按普通账户删除语义执行，删除后父行聚合刷新。
- 内部运行时写入（健康、冷却、质量、余额）不受上述编辑边界影响。

## 8. 删除与保留期清理

### 8.1 父删除

`DELETE /account-families/{id}`：

1. 锁定父行和全部子账户；
2. 族账户不进入授权域，父删除不检查/撤销授权；授权端点对父/子 ID 一律拒绝；
3. 软删全部子账户（复用单账户删除的授权/标签/健康墓碑/分组统计清理链），再软删父容器；响应返回成员 ID 列表；
4. 父删除后主列表不再显示；子账户不再出现在任何候选/列表/选项；
5. 失败整体回滚，不允许“父已删、子仍活”。

### 8.2 到期清理敏感数据与空父容器

子账户与普通 AI 账户执行相同的逻辑删除和一个月等待期，详见[核心功能设计](核心功能设计.md)中的 T344。

- 子账户到期后清除敏感字段并将 `family_id` 置空，保留 ID 与独立历史统计。
- 仅当父容器已软删且没有任何账户引用时，才删除 `account_families` 行。
- 发现父容器未软删但已无子账户、或父已删仍有活子账户时 fail-closed，记录并告警，不静默删除；
- 父容器 `family_id` 外键 `ON DELETE RESTRICT`，禁止在仍有引用时物理删除父行。

一期只做上述最小清理，不新增族级保留策略。

## 9. 调度契约（只读确认，不改代码）

- 子账户是普通 `accounts` 行，继续通过 `group_accounts` 进入现有候选查询；
- 父容器不在 `group_accounts`，不进入候选，也不存在“先选父、再选子”的二级派发；
- 候选 SQL 和 `orderChainCandidateRowsForDispatch` 增加族档位复合排序键；`applyHotQualityOrder`、同层探索、会话亲和、账户并发槽、失败切换的算法不变，但它们的 tier 键统一消费投影后的七元族级复合键（见下条），保证同层只在同族级键内成立；
- 复合排序键：
  - 族内子账户：`(family_fallback, family_super, family_tier, child_fallback, child_super, accounts.priority)`；
  - 独立账户：`(own_fallback, own_super, own_priority, false, false, 0)`，与既有“只按自身特权与 priority 排序”行为等价；
  - 比较顺序在现有 `model rank` 之后插入族级 `fallback → super`，再比 `family_tier`；随后在族内比子账户 `fallback → super → priority`，仍在质量分之前；
- 候选装配把上述复合键投影进 `AccountCandidate`（族级生效键 + 子账户自身键）。下游热质量分层、同层探索、会话亲和、账户并发槽与失败切换统一使用七元 tier `model:family_fallback:family_super:family_tier:child_fallback:child_super:child_priority`；独立账户按单账户族映射自身键到族级三键、子账户三键为零。算法本身不变，但质量或容量重排不得把低族层候选提到高族层之前；
- 子账户的优先级、状态、并发/RPM 由现有账户调度使用；父行只汇总；
- 子账户优先级只在同族内表达顺序；跨族先比族级特权和 `family_tier`，再比子账户 priority。族关系本身不参与候选资格，只参与排序；
- 族档位不是候选闸门：高档位族的子账户不可用时，低档位族可直接承接，不存在“必须等高档位族恢复”；
- 父容器没有 `priority`、不进入 `group_accounts`；父行优先级列显示族档位数值（不加“族”前缀/标签），可像普通账户优先级一样直接行内编辑，编辑的是 `family_tier`，不改变子账户 priority；
- 族级“整族超级优先 / 整族降级备用”（界面上带「整族」前缀，见 §13.5）是父层级排序键：父编辑的“特权”下拉只写父表，影响整族候选分层，不写子账户标记；子账户自己的超级优先/降级备用只在同族兄弟之间排序，不能越过族级特权和族档位；
- 族级锁死是候选切换边界：`account_families.lock_enabled` 开启后，请求在族内子账户之间切换，不切出该族；族内没有可用候选时按既有锁死失败语义返回/交接（“没有可用候选”指请求已进入该族后族内耗尽；若整族在候选阶段无可用子账户，则该族不进入本次候选集合，其他族正常承接——锁死不改变候选资格）。它不写子账户 `account_lock_states`；子账户自己的锁死仍是账户级更强约束，二者同时存在时子账户锁死优先；
- 父级并发/RPM 不是共享总闸，请求只占子账户自己的槽；
- 父编辑只改父容器与子账户共享配置、族档位和族级特权，不写任何父级运行态；
- 需要证明“父容器不是候选”的定向用例：`group_accounts` 不含父 ID；父容器 ID 不出现在候选结果；子账户仍正常命中。

## 10. 枚举面与功能边界

### 10.1 枚举面

| 面 | 一期行为 |
| --- | --- |
| `GET /accounts` | 返回父行 + 普通独立账户；子账户不单独返回。 |
| 本人列表与筛选导出 | 本人列表平铺独立账户和子账户，子账户带 `familyId`，桌面和移动端均不可批量勾选。本人筛选导出逐页沿用平铺视图，禁止由命中的子账户扩大为整族。混合结果跳过子账户并计入 `skippedAccounts`，只命中子账户返回 400。管理面筛选仍按 §10.4 导出父行。 |
| `GET /accounts/options` | 排除 `family_id IS NOT NULL` 的子账户；父容器不是账户选项，不返回。 |
| 分组账户选项/分组详情 | 子账户仍按真实账户计数；主列表按父行折叠。一期接受“分组统计按 Key 计、主列表按族计”的差异。 |
| 授权来源/授权实例候选 | 族子账户不可选；父容器没有账户行，不可授权；不提供族授权（§10.2）。 |
| 导入/导出/批量编辑/流量迁移 | 子账户不出现在批量选择、克隆来源、迁移目标等候选列表里；父行可勾选参与批量导出、批量编辑、批量启停和批量删除。父子关系按 §10.4 的嵌套结构导出/导入（v5 先于族创建上线），不按独立账户平铺；批量编辑子账户时拒绝，父行走族级批量端点。子账户行自己的单账户流量迁移走普通账户入口，只作用于该子账户（§13.5）；子账户不提供克隆。 |
| 演练场/会话绑定 | 子账户 ID 按不存在处理；父容器不是账户，不能绑定。 |

### 10.2 授权

- **不支持族授权（2026-12-12 用户裁决）**：父子账户不参与授权域，父容器和子账户都不能作为授权来源、授权实例或批量授权对象；父层不提供“授权整族”入口。
- 创建族时不产生授权关系；普通独立账户的授权行为不变。
- 授权创建/变更端点必须复核 `family_id`：子账户和父容器 ID 均拒绝，不能只依赖前端候选过滤。
- 现有授权是账户粒度：`resource_authorization_sources` 指向来源账户，领取时创建一条 `accounts` 授权实例并绑定接收方分组；父容器不是 `accounts` 行，不能直接作为来源。实现族级授权需要新增族级 grant/source/runtime 或批量 fan-out 机制，复杂度与父子账户一期同量级，因此不做“先留字段、以后补”的预留。
- 未来如产品确需族授权，必须另立项目重新设计 schema、领取/停用/回收/到期、网关候选、授权中心聚合、用量归属和测试，不在本设计的任何分期中实施；当前不保留 A1/A2/A3 选项或待办。

### 10.3 其他边界

- 族按子账户数计入 AI 账户创建上限；父容器不占额。
- 父容器没有余额；余额查询/展示仍按子账户，父行不求和。
- 父容器没有健康检查；子账户健康检查不变。
- 父编辑的共享字段 fan-out 可能让全部子账户进入 `pending_test`（后台探测开启时）；UI 保存前必须提示“整族将暂时不可调度”。
- 族档位只影响族间排序，不改变子账户状态、健康检查、并发/RPM 或额度；族级「整族降级备用」让整族进入备用分层，不写子账户标记，UI 保存前必须提示“整族只在主池不可用后才会尝试”；子账户自己的超级优先/降级备用只在族内同级排序。
- 父级“更多”操作是族级动作，不把父行当普通账户：整族超级优先/整族降级备用/族级锁死写父级字段；停用/启用、迁移流量是覆盖全部子账户的批量动作，执行前必须显示影响子账户数，结果按子账户汇总。特供、清理运行状态、人工隔离只在子账户层级提供。子账户的同类操作只写该子账户，不产生族级效果。
- 子账户 Base URL/分组等父基线字段只读；子账户走普通账户入口修改这些字段时由 store 层拒绝。
- 子账户不提供克隆；族关系随嵌套导出/导入保留（§10.4），不再返回“族关系丢失”警告。
- 父子账户对六个能力域通用：`capabilityDomain` 是族详情与成员的必带字段（缺省 `chat`），父编辑按该域账户表单的共享字段集渲染；对话域的策略与模型卡、媒体域的媒体参数块都按“父层共享 / 子账户专属”同一规则划分，不把父子逻辑写死在对话域组件里。

### 10.4 父子账户导出与导入（v5）

现有导入协议 v4 是扁平 `accounts` 数组，导出子账户会丢失族关系。2026-12-12 用户裁决：导出使用项目原生数据结构并保留父子关系，嵌套表达；导入同样接受嵌套结构。2026-12-13 裁决：**v5 先于族创建上线**，v5 嵌套导出/导入、逐族事务和导入冲突策略完成后，才开放 `relationMode=family`；不是“先上族创建、P6 再补导出”。

```json
{
  "type": "juhe-ai-account-import",
  "version": 5,
  "families": [
    {
      "ref": "family-prod",
      "name": "生产主力池",
      "baseUrl": "https://api.example.com",
      "groupName": "生产分组",
      "familyTier": 2,
      "superPriorityEnabled": false,
      "fallbackEnabled": false,
      "lockEnabled": false,
      "accountExpiresAt": null,
      "shared": {
        "providerCode": "gpt",
        "protocolFamily": "openai",
        "capabilityDomain": "chat",
        "protocols": ["chat_completions"],
        "testProtocol": "chat_completions",
        "supportedModels": [{ "model": "gpt-4o", "matchMode": "exact" }],
        "healthCheckModel": "gpt-4o",
        "proxyPoolRef": "proxy-pool-pool-hk",
        "tags": ["生产"],
        "availabilitySchedule": null,
        "temporaryUnavailableContinuousProbeEnabled": true,
        "backgroundProbeEnabled": true,
        "modelMappings": [],
        "serviceTierOverride": null,
        "reasoningEffortOverride": null,
        "errorPolicyRules": [],
        "responseInspectionRules": []
      },
      "members": [
        {
          "ref": "family-prod-1",
          "status": "pending_test",
          "credentials": { "api_key": "sk-..." },
          "priority": 10,
          "concurrencyLimit": 20,
          "rpmLimit": 1000,
          "superPriorityEnabled": false,
          "fallbackEnabled": false,
          "notes": ""
        }
      ]
    }
  ],
  "accounts": []
}
```

语义：

- `accounts` 仍承载独立账户，行为与 v4 相同；`families` 承载父容器与成员，二者可同时出现；总数按“独立账户 + 全部成员”计，仍受单次 50 个账户上限约束。
- 族级 `shared` 使用父编辑 `shared` 的字段名（§7.1），不包含 `api_key`、`name`、`status`；v5 wire 额外携带连接身份 `providerCode`、`protocolFamily`、`capabilityDomain`（导入侧据此解析 preset；父表 canonical `shared_config` 不存这三项，分别落顶层列）。代理池绑定在 v5 wire 以 `proxyPoolRef`（导出侧）或 `proxyPoolId` 接受，解析后落父表 canonical `proxyPoolId`；导出 `ExportFamilyShared` 只写 `proxyPoolRef`、无 `ProxyRef`；旧直连键 `proxyRef`/`proxyProfileId` 在 `shared` 出现时整族 failed，message 为「账户仅支持绑定代理池（proxyPoolRef/proxyPoolId）」。成员只带子账户专属字段（Key、状态、调度参数、特权、说明）与 `ref`，不重复连接、模型、分组、代理池、标签；锁死/余额查询/额度恢复等子账户配置当前不进入 v5 wire，不随导出/导入迁移。
- 成员 `name` 不进入 v5 wire：导入时按族名生成 `<族名>-1`…`<族名>-N` 编号名，成员名冲突按派生名判定；导出不回写成员名。
- `familyTier`、族级特权、`lockEnabled`、`accountExpiresAt` 在族级；`priority`、并发/RPM、子账户特权在成员级。
- 导入逐族事务：父容器 + 全部成员任一失败整族回滚，不留下空父容器或部分成员；成员少于 1 或超过 20 拒绝该族。
- 五域族 `shared` 的 `protocols` / `testProtocol` 必须为空；出现非空值按字段非法处理，预览阶段整族失败、`canImport=false`，执行期也不会写出带协议的 canonical。
- 预览阶段任一族计划失败（字段/成员/上限不合法）时整份导入 `canImport=false`，与现有独立账户预览的 all-or-nothing 确认口径一致；执行阶段的族名/成员名/成员 Key 冲突才按“该族失败、其他族继续”隔离。
- 导入仍执行分组/代理池/标签解析、重复账户检查、`active → pending_test` 安全转换与权限校验；族名、成员名或成员 Key 任一冲突时该族整体失败（`skipDuplicates` 不会把族内冲突降级为跳过），其他族继续执行，不静默改关系。
- 导出：父行导出为 `families[]`，成员嵌套在 `members[]`；独立账户仍导出为 `accounts[]`；不再产生“族关系丢失”警告。子账户不按独立账户平铺导出：直接选择子账户 ID 或筛选命中子账户时跳过并计入 `skippedAccounts`，子账户只能随父行导出。纯独立账户导出上限 500 个账户；选择或筛选命中父行时按整族 v5 导出，与导入协议共用“独立账户 + 全部成员”合计 50 个账户上限。P4 起按列表筛选导出与主列表同口径命中父行：`CollectExportIDs` 返回的 `afam_` 前缀 ID 转入 `familyIds` 按整族嵌套导出，独立账户 ID 仍走 `accounts[]`，混合结果输出 v5；`summary.matchedAccounts` 记录命中的父行 + 独立账户数，成员随父行计入导出账户数。父行批量导出、父子混选与筛选导出均不把子账户当独立账户平铺；父行 `shared` 的代理池绑定写 `proxyPoolRef`（无 `ProxyRef`），导出恒不产出 `proxies[]`。
- v5 读取侧保留 v4 兼容：v4 包没有 `families`，按独立账户导入；v5 包可以只有 `accounts` 或只有 `families`。写入侧仍执行相同的字段严格校验。

## 11. schema、迁移与回滚

### 11.1 schema

- revision 47：新增 `account_families` 表、`accounts.family_id` 列、外键和索引；加法式，无存量数据迁移。
- fresh 库与升级库同一终态；golden 语句数、schema 钉值测试同步。
- revision 47 引入 `business-postgres-gateway-v33`，`BusinessSchema` 登记 `account_families` 表和 `accounts.family_id` 列/外键。
- revision 48 增加已删除账户清敏与手动测试索引。当前版本要求和升级顺序以[部署指南](../deploy/部署指南.md)为准，先升级数据库再启动新二进制。
- 同步部署文档：`docs/deploy/部署指南.md`、`docker/single-server/README.md`、`docs/deploy/linux/README.md` 的 revision 47 初始化/升级序列；不新增 env/compose/运行时目录。

### 11.2 存量数据

- 存量账户全部 `family_id = NULL`，列表、调度、编辑、删除、授权行为不变。
- 不自动把存量多 Key 拆分账户合并为族；需要族时重新创建，或等 1.1 的成员新增能力。
- 创建族时父名/子编号名与存量账户名冲突则整批拒绝，不部分落库。

### 11.3 回滚

以下为父子账户引入时的 47 → 46 回滚边界。涉及 revision 48 时先按当前部署指南停写并恢复备份，禁止旧 jobs 接管新版清理任务。

- 旧二进制代码不认识 `account_families` 和 `accounts.family_id`，会忽略；子账户仍是普通 `accounts` 行并有 `group_accounts` 绑定。但启动门禁按 `schema_state` 判定，回滚能力取决于升级相：用 `upgrade --phase=expand` 完成 rev47 时 `min_readable_binary_revision` 保持 46，旧二进制可启动并继续调度子账户；用默认 `--phase=all` 时 `min_readable_binary_revision` 抬到 47，旧二进制会被 `binary < minReadable` fail-fast，回退只能恢复升级前备份（或经明确授权把 `schema_state` 的 revision/min_readable 调低，不推荐，且不得让旧代码写族账户）。
- 可回滚（expand 相）时父行/子账户管理子页面消失，子账户按普通账户显示；这是可接受的一期回滚形态。
- 不恢复升级前备份的回滚不删除 `account_families`/`family_id`；再次升级后族关系仍在。恢复备份的回滚则回到 rev46 形状，族数据随备份窗口丢失。
- 回滚窗口内不要用旧前端编辑族子账户；旧二进制没有 `family_id` 写保护，可能改子账户共享字段造成漂移。需要写操作时先升级回支持族的版本。
- 升级前停止旧 jobs 并等在途任务退出，避免旧逻辑删除子账户与历史用量。

## 12. API 契约摘要

| 方法/路径 | 说明 |
| --- | --- |
| `POST /accounts/batch` | 新增 `relationMode`；`independent` 缺省，`family` 创建父容器 + 子账户。 |
| `GET /accounts` | 返回 `rowType = "family"` 父行（聚合成员数/可调度数/状态计数/并发/RPM/用量、族档位与族级锁死，`effectiveAvailability`/`availabilityPresentation` 按聚合状态映射）。不返回子账户，不提供 `familyId` 筛选。读取指定族的子账户使用 `GET /account-families/{id}/members`。 |
| `GET /accounts/options` | 排除族子账户。 |
| `GET /account-families/{id}` | 父编辑上下文（父字段 + 父表 canonical `shared` + 成员数 + `familyTier` + 族级特权 + `lockEnabled`）；不返回成员专属字段编辑列表。 |
| `PATCH /account-families/{id}` | 父编辑；只接受父层字段（Base URL、分组、到期）、`shared`（整包覆盖父表 canonical JSON；只接受 `proxyPoolId`，携带已退役 `proxyProfileId` 定制 400）、`familyTier`、族级特权和 `lockEnabled`，CAS + fan-out；同值字段 no-op；`members`、子账户专属字段、`shared` 内的连接身份/`credentials` 直接 400。 |
| `POST /account-families/batch-update` | 父行批量编辑（最多 100 个父目标）；只接受 `targets` 与 `updates` 的共享配置/族级档位/族级特权/族级锁死，`shared` 按字段合并到父现有 canonical（未提交字段保留）；逐父独立事务，失败/冲突进 `skipped`；与 `accounts/batch-update` 分离，不能把父 ID 当账户 ID 写入。 |
| `POST /account-families/{id}/lock` / `unlock` | 族级锁死开关；只写父表，不写子账户锁死。 |
| `POST /account-families/{id}/status` | `{ status: "disabled" \| "active" }`：停用写全部子账户，启用只恢复已停用子账户。 |
| `POST /account-families/{id}/traffic-migration` | `{ targetAccountId, sourceStatus }`：整族迁出；可调度子账户整批处理，不可调度跳过并计数。 |
| `GET /account-families/{id}/members` | 子账户管理子页面数据；返回与 `GET /accounts` 相同的 `AccountListItem` 行形状，每行带 `familyId` 与只读 `apiKeyPreview`（首 8 位 + `...` + 末 8 位）。 |
| `POST /account-families/{id}/members` | 新增子账户：只接受 `apiKey`、`priority`、`concurrencyLimit`、`rpmLimit`（以及可选的子账户专属字段）；共享配置从父层继承；单族最多 20 个，同族重复 Key 拒绝；与父 `configRevision` 同事务推进。 |
| `DELETE /accounts/{id}` | 子账户走普通删除入口；若该子账户是最后一个成员，同事务软删父容器并返回 `familyDeleted/familyId`，不得留下空父容器。 |
| `DELETE /account-families/{id}` | 软删父容器 + 全部子账户（复用账户删除清理链）；整族删除的显式入口。 |

最终路径以实施计划为准；新增端点必须复用现有鉴权、owner scope、操作日志和错误码风格。

## 13. UI 要点

### 13.1 批量创建

- 创建表单不提供“账户关系”单选，不在表单内常驻父子预览；
- 点击创建时按 Key 数量决定：单 Key 直接创建普通账户；多 Key 弹确认框，先选择“多账户：创建 N 个独立账户”或“父子账户：1 个父账户 + N 个子账户”；
- 选择父子账户时提示“父账户不持 Key，所有 Key 属于子账户”，并显示父名称和子账户编号名；
- 选择多账户时沿用现有批量创建确认与提交行为。

### 13.2 主列表

- 父行保留全部列，名称单行；成员数量只在状态列 `N/M 可用` 中呈现，不再重复描述；
- 父行优先级列显示族档位数值，展示与行内编辑形态和普通账户优先级一致，不加“族”前缀/标签；子账户行仍显示自己的数字优先级；
- 聚合状态、并发/用量合计、分组正常展示；RPM 任一子账户不限时显示「不限」，否则显示有限值合计；父行显示父层共享的到期、代理池、标签、时间计划值，不再用 `—` 掩盖已配置字段；父行状态列在 `N/M 可用` 旁展示族级超级优先/降级备用标签。桌面和移动端的父行聚合状态为 `schedule_out_of_window` 时另显示蓝色「非时间段」标签。可用数提示中单列 `statusCounts.scheduleOutOfWindow`，包括正常和时段外成员并存的情况。
- 父行可勾选参与批量编辑、批量导出、批量启停和批量删除；父子混选批量编辑按字段分别作用，父不支持的并发/RPM/子账户优先级/Key/说明等字段只作用于普通账户，结果按成功/跳过汇总；
- 操作列保留“成员”“编辑”两个入口；删除整族和族级操作合并进“更多”，桌面与移动端可见操作不超过三个；
- “编辑”打开父编辑表单；“删除整族”在“更多”内二次确认“将删除父账户和 N 个子账户（N 把 Key）”；
- 子账户不出现在主列表，不提供行内展开。

### 13.3 子账户管理子页面

- 父行“成员”进入子页面，顶部显示父账户名称、聚合状态标签（`N/M 可用`）、“返回账户列表”，右侧提供“添加账户”；族档位在主列表父行的优先级列查看与行内编辑，子页面顶部不重复展示；
- 子页面复用主账户列表的列、排序、行操作和移动端卡片；子账户是普通账户，展示与操作同主列表一致；首列标题为「API Key」，单元格显示 Key 掩码，不展示内部名称（2026-12-12 用户裁决）；
- 子页面不提供行选择（多选列）：子账户不参与批量动作（§10.1），表格不出选择列，移动端卡片也不出选择框（2026-12-12 用户裁决）；子页面不存在“成员删光”的空态，最后一个子账户删除时父账户一并删除（§5.3）；
- “添加账户”弹窗只包含 API Key、优先级、并发上限、每分钟请求上限四项；其余共享配置由父层继承，弹窗里不放共享字段，避免用户误以为可单独覆盖；添加成功后成员列表与父行聚合即时刷新（2026-12-12 用户裁决）；
- 子账户的超级优先/降级备用、特供、迁移流量、锁死、清理运行状态、人工隔离、停用/启用只作用于该子账户，不产生父行族级效果；父行对应操作按 §13.5 覆盖全部子账户；
- 编辑打开现有账户编辑弹窗；标题栏不显示名称输入，改为“编辑子账户 + Key 掩码 + 协议徽章 + 状态”；父基线字段（Base URL、分组、共享配置、策略与模型）只读，子账户专属字段（Key、状态、并发/RPM/优先级/特权、锁死配置、余额查询配置、说明）按普通账户维护；
- 只读形态：弹窗里不放说明文案（2026-12-12 用户裁决：去掉顶部说明，只读范围与规则写在本文件），也不逐个字段堆提示；只读区域整体置灰、鼠标与键盘都不可操作，值照常显示；其中“错误处理策略”“响应检查策略”两个面板在只读形态下连同每条规则的明细一起展开，继承的系统规则与父层规则（优先级、动作、匹配条件、恢复策略与时长、说明）直接可见，卡内的增删、移动、清空等编辑动作不显示。只读范围：Base URL、加入分组、代理池、支持模型与协议、检查模型、账户标签、时间计划、后台自动探测与持续恢复探活、错误与响应规则、策略与模型（账号模型别名、上游请求覆盖）；到期时间随父基线一起只读（到期由父编辑 fan-out 到全部子账户）。只读字段的值不进保存差量；子账户专属字段保持可编辑（2026-12-12 用户裁决：子账户能配置的字段不禁用）；
- 子账户行不提供“绑定分组”入口：分组属于父基线，在父编辑中修改；
- 测试、单账户流量迁移使用与普通账户相同的弹窗；子账户不提供克隆（2026-12-12 用户裁决），需要新增 Key 走“添加账户”，需要独立账户走普通创建；
- 子账户优先级与特权只在族内排序；规则写在本文件与特权设置的成功提示里，子页面不额外显示规则提示，减少视觉干扰（2026-12-12 用户裁决）；
- 删除走普通账户删除确认；删除最后一个子账户时确认框改为提示“父账户也会一并删除”，确认后同时删除父容器与子账户；删除后父行聚合刷新；
- 无独立筛选/分页（族成员上限 20）。

### 13.4 父编辑表单

- 父编辑只编辑父层字段：父名称（标题栏行内编辑）、Base URL、分组、到期时间、族档位、族级特权和共享配置；不包含子账户表格；
- 父编辑复用普通账户编辑的标题栏与分区布局（常用配置 / 高级配置折叠卡），不另造父专用表单样式，也不改普通账户表单的字段名称与排列；父不支持的字段不显示（API Key、并发上限/每分钟请求上限、锁死配置、余额查询配置、说明），弹窗里不放单独说明横幅；
- 调度参数卡与普通账户同形，只保留两项：优先级（父层即族档位，字段名与普通账户一致）与特权；并发上限、每分钟请求上限不显示（子账户专属）：
  - 优先级：整数，越小越靠前；只改父表，不 fan-out 到子账户 priority；列表父行也可直接行内编辑同一字段；
  - 特权：`无 / 整族超级优先 / 整族降级备用` 下拉，控件与普通账户表单同形，选项名带「整族」点明作用维度（2026-12-12 用户走查）；写父表父层级，影响整族候选分层，不修改子账户自己的特权；
- 子账户自己的特权在子账户编辑与成员列表行操作菜单维护，只在同族兄弟之间排序；
- 共享字段保存 fan-out 到全部子账户；Base URL 只允许在父层修改；
- 保存整体事务 + 父 `expectedConfigRevision` CAS；冲突提示刷新，不部分保存；
- 表单沿用账户编辑的两段式，不另造独立小节名：
  - 「常用配置」：标题栏行内父名称、Base URL、支持模型、对话域支持协议/检查协议、检查模型、代理池、加入分组、账户标签；五域协议由能力域唯一决定，不在父编辑里展示（标题栏协议徽章已显示当前协议），提交时保持空值；不显示 API Key 与说明；小节提示“保存后同步到全部子账户”；
  - 「高级配置」：调度参数（优先级/特权）、策略与模型（账号模型别名、上游请求覆盖）、稳定性与锁死（仅后台自动探测与持续恢复探活）、余额与到期（仅到期时间）、时间计划、错误与响应规则；不显示余额查询；折叠卡与账户编辑使用同一个卡片外壳组件，默认全部收起，摘要行在收起时显示当前值。媒体域与普通账户编辑同口径，不展示持续恢复探活与上游请求覆盖（值随 `shared` 原样保存，不因隐藏被清空）：

    | 卡片 | 字段 | 摘要行 |
    | --- | --- | --- |
    | 调度参数 | 优先级（族档位）、特权 | `优先级 N · 非特权` / `整族超级优先` / `整族降级备用` |
    | 策略与模型 | 账号模型别名、服务等级/思考级别覆盖 | `别名 N 条`；有请求覆盖时追加 `· 请求覆盖` |
    | 稳定性与锁死 | 后台自动探测、持续恢复探活 | `探活开/关`；探测关闭时 `手动模式 · 探活开/关` |
    | 余额与到期 | 到期时间 | `到期 <时间>` / `未设置到期` |
    | 时间计划 | 时间计划 | 同账户编辑：`未启用` / `已启用 N 个时段 · 时段外仅暂停调度` |
    | 错误与响应规则 | 错误处理规则（含系统规则覆盖）、响应检查规则 | `错误 N 条 · 响应 N 条` |

  - 没有子账户时隐藏共享字段与共享配置卡，保留父层基线字段，并显示“暂无子账户，共享配置不可编辑”；
  - 共享配置直接读父表 canonical `shared_config` 展示；父层不提供「从上游同步模型」（父容器不持有 Key），模型候选按父表连接身份的厂商与协议档案过滤；
  - 代理池、标签、模型目录的候选沿用账户编辑同一套选项加载器与懒加载时机（代理选项为池-only）；
  - 弹窗宽度与账户编辑一致（860），桌面端内容区滚动、标题与保存按钮固定；窄屏断点 640px，单列整页滚动；
- 保存前确认合并为一次（校验通过后、提交前），仅在以下任一情况出现时弹出，确认后才提交；取消则弹窗保持、输入保留；其余保存不弹窗：
  - 连接类字段（Base URL、支持协议、检查协议、代理池）发生变化且后台自动探测开启：标题“保存后整族可能进入待检查，期间不可调度”，内容列出本次变更的字段，并说明“将同步到 N 个子账户；检查通过前整族不可调度”；
  - 族级特权由非「整族降级备用」改为「整族降级备用」：标题“整族设为降级备用”，内容“整族只在主池不可用后才会尝试：其他账户可用时，本族子账户不承接请求”；
- 关闭「后台自动探测」开关沿用账户编辑的确认交互（取消回弹），文案按整族表述；
- 规则说明放在提示气泡与本文件里，不在表单正文堆叠说明文字；
- 成员新增在子页面右上角“添加账户”完成（§5.3/§13.3）；父编辑不提供新增/移除成员按钮。子账户删除走子页面普通账户链路，最后一个子账户删除时连带删除父账户。

### 13.5 父行“更多”操作与子账户操作边界

父行“更多”菜单提供以下动作；子账户仍使用普通账户菜单，两者行为不同，不共用一套语义：

| 操作 | 父行（族级） | 子账户（账户级） |
| --- | --- | --- |
| 整族超级优先 / 整族降级备用（父行名称）<br>超级优先 / 降级备用（子账户名称） | 写 `account_families` 族级特权，整族参与父层级分层；两者互斥；不写子账户标记 | 写该子账户 `accounts` 标记，只在同族兄弟之间排序 |
| 特供 | 不提供父级入口（2026-12-12 用户裁决）；特供只在子账户层级设置，避免父级批量占用名额 | 只改该子账户的 `expedited_recovery_enabled`，名额按该账户计数 |
| 迁移流量 | 整族迁出：把全部可调度子账户已绑定的会话迁到同一目标独立账户，并统一设置子账户状态；不可调度子账户跳过并计数；目标必须同分组/同系统账户/同协议 | 只迁移该子账户的会话，只改该子账户状态，不影响兄弟 |
| 锁死 | 族级锁死：请求只在族内子账户之间切换，不切出该族；不写子账户锁死 | 账户级锁死：该账户失败时不切到任何其他账户，包括同族兄弟 |
| 清理运行状态 | 不提供父级入口（2026-12-12 用户裁决） | 只清理该子账户 |
| 人工隔离 | 不提供父级入口（2026-12-12 用户裁决） | 只隔离该子账户 |
| 停用 / 启用 | 停用写全部子账户；启用只恢复已停用子账户 | 只停用/启用该子账户 |

交互约束：

- 全部迁入/迁出的目标账户候选默认取当前已加载页；输入关键字时按同系统账户、同分组、可调度条件跨页搜索并合并去重，不要求用户先翻到目标所在页。子账户作为来源时，候选池为同族兄弟 + 搜索到的独立账户；父容器和子账户不作为整族迁出目标。
- 父级批量动作执行前必须显示影响子账户数；执行后按成功/跳过/失败汇总，不把 N 次结果压缩成一句“成功”。
- 父行可勾选参与批量编辑/导出/启停/删除；父子混选批量编辑按字段分别作用，共享字段写父族并 fan-out，并发/RPM/子账户优先级/Key/说明等父不支持字段只写普通账户并在结果汇总跳过；父行不能直接写入 `accounts/batch-update`。
- 父级迁移对可调度子账户整批处理，任一失败整批回滚。
- 子账户操作只刷新该子账户并重算父行聚合；父级批量操作完成后统一刷新父行。
- 父级锁死与子账户锁死是两套独立事实：父级开关不写子账户 `account_lock_states`，子账户锁死也不改变父级开关。
- 父行上的族级特权统一写作「整族超级优先 / 整族降级备用」：父行状态标签、父行“更多”菜单（开启项与取消项）、父编辑“特权”下拉、移动端卡片的备用后缀（「整族备用 / 整族备用暂停」）同一口径，用户不需要靠所在行推断作用维度（2026-12-12 用户走查）。子账户沿用账户级名称「超级优先 / 降级备用」，与普通账户一致；“只在族内排序”的规则写在本文件与操作成功提示里，子页面不另加说明。
- 族级「整族降级备用」由关变开时，两个入口（父编辑保存、父行“更多”菜单）弹出同一份确认（文案见 §13.4），确认后才写入。

## 14. 验收标准

1. **创建**：创建表单无账户关系选择；多 Key 点击创建时出现“多账户 / 父子账户”选择，选择父子模式后 N 把 Key 创建 1 个父容器 + N 个子账户；父无 Key；子账户有 `family_id`、同分组、Base URL 副本；任一失败整批回滚；单 Key 和多账户模式行为不变。
2. **列表**：主列表只显示父行和普通独立账户；子账户不单独出现；父行名称单行、成员数只在状态列 `N/M 可用`；父行优先级列显示族档位数值且可直接行内编辑；聚合状态、并发/用量求和正确，RPM 任一子账户不限时显示「不限」；父行显示父层共享的到期、代理池、标签、时间计划值；普通账户行不变。
3. **族级排序与特权**：父编辑保存族档位后只改父行、不改子账户 `priority`；族级特权只写父行，不改子账户标记；候选排序按 `族级 fallback/super → family_tier → 子 fallback/super → 子 priority`，独立账户按“自身 fallback/super → 自身 priority”参与；A 族 1 → B 族 2 → C 族 3 时，B 的子账户不会插到 A 前，C 不会插到 B 中间；子账户超级优先只在本族内领先，不能越过族档位和族级特权；热质量与容量重排只在同一七元 tier 内生效，不得跨族层；高档位族子账户不可用时低档位族可直接承接。
4. **子账户管理子页面**：父行“成员”进入子页面；返回全部子账户且行形状与 `GET /accounts` 一致，列、排序、行操作、移动端卡片与主列表一致；首列显示 API Key 掩码而非内部名称；无行选择（多选列）；编辑打开普通账户编辑弹窗，标题显示 Key 掩码，父基线字段（含策略与模型）只读、子账户专属字段可编辑；删除走普通账户确认并刷新父行聚合，删除最后一个子账户时先提示父账户一并删除；无独立筛选/分页；不提供克隆。
5. **父编辑**：只包含父层字段、族档位、族级特权和共享配置（模型与协议、策略与模型、代理与标签、时间计划、错误与响应规则、探测开关），不包含子账户表格；共享字段以 `shared` 整包提交并 fan-out；请求带 `members`、子账户专属字段或 `shared` 内的连接身份/`credentials` 返回 400；`expectedConfigRevision` 冲突 409 且零写入；子账户直接修改父基线字段被拒；连接类字段变化且后台探测开启时保存前出现待检查确认，改为族级降级备用时保存前出现主池确认。
6. **父删除**：软删父容器和全部子账户；无活子账户；成员 ID 响应正确；族账户不参与授权，删除不检查/撤销授权；普通子账户删除最后一个成员时同事务删除父容器并返回 `familyDeleted`。
7. **添加子账户**：成员页“添加账户”只要求 API Key、优先级、并发上限、RPM；共享配置自动继承；后台探测开启时新成员 `pending_test`，关闭时直接可调度；同族重复 Key 与超过 20 个成员被拒；添加后父行聚合即时刷新。
8. **调度不变**：父容器不在候选池；子账户仍为普通候选；新增族档位复合排序键后，派发重排、热质量、同层探索、会话亲和、并发槽、失败切换的算法不变，但其 tier 键统一为七元族级复合键，质量/容量重排不得跨族层；父行并发/RPM 求和不是准入闸门。
9. **枚举面与批量**：子账户不出现在主列表/options/授权/批量/流量迁移民用候选；父行可勾选参与批量导出、批量编辑、批量启停和批量删除；父子混选按字段分别作用，父不支持字段只作用普通账户并汇总跳过；分组统计按子账户计；父子关系按 §10.4 v5 嵌套导出/导入，v5 先于族创建上线；子账户不提供克隆。
10. **schema**：fresh/升级库 rev47 成功；`account_families`（含 canonical `shared_config`、连接身份/到期顶层列、`family_tier`、族级特权、`lock_enabled`）、`accounts.family_id`、外键、索引齐全；`contracts.BusinessSchemaVersion` v33 同步；golden 一致；无数据迁移。
11. **回滚**：以 `--phase=expand` 升级时旧二进制可启动，子账户仍可按普通账户调度；默认 `--phase=all` 会把 `min_readable_binary_revision` 抬到 47，旧二进制需恢复升级前备份后回退；可回滚形态下父行消失；未恢复备份时再次升级族关系仍在。
12. **清理**：软删父容器在最后一条引用解除后清理。活子账户阻止清理，已清敏子账户的 ID 和统计仍可追溯。
13. **测试**：按 `test-strategy` 只跑本次影响面；Go 三项目 build + 定向测试；前端 lint/typecheck/build；不主动全量测试。
14. **文档**：§16 清单同批同步；独立复审无 blocker。
15. **父行操作**：父级“更多”菜单提供整族超级优先/整族降级备用、迁移整族流量、族级锁死、停用/启用整族；族级特权/锁死只写父表，批量动作覆盖全部子账户并按成功/跳过汇总；子账户同类操作（含特供、清理运行状态、人工隔离）只写该子账户，父行聚合刷新。
16. **能力域**：父子账户在 chat / embedding / rerank / video / audio / image 六个域都可创建、展示、编辑和删除；父编辑按域复用该域账户表单的共享字段；不得只在对话域可用。
17. **父行批量操作**：父行可勾选；批量编辑支持共享配置、族级档位/特权/锁死；批量启停、批量删除、批量导出按族级执行；父子混选时并发/RPM/子账户优先级/Key/说明等字段只作用普通账户，结果汇总成功/跳过/失败；父批量编辑不得直写父 ID 到 `accounts/batch-update`。

## 15. 实施分期

> 2026-12-13 顺序调整：P2 先落 rev47 schema（canonical `shared_config` + 顶层连接身份/到期列）+ 六域共享/专属字段契约 + v5 嵌套导出/导入；**v5 可用后才开放 `relationMode=family`**。原 P6 的“导入导出、全能力域”并入 P2/P3，不再作为独立阶段；父行批量编辑/导出/启停/删除并入 P4/P5。以下旧分期文字按此顺序理解。

1. **P0 设计确认**：本文定稿；不再讨论父账户调度。
2. **P1 前端实现（2026-12-12 用户裁决，先于后端）**：管理面账户页直接落地父子账户界面，按最终形态实现，不提供“预览/退出预览”开关或 Mock 横幅，界面上不出现“预览 / 接后端后接入”一类占位说明；创建表单不显示账户关系，多 Key 提交确认时选择“多账户 / 父子账户”并显示编号名；主列表渲染父行（名称单行、数量只在状态列、优先级列显示族档位）和成员图标；父行“更多”菜单提供族级特权、迁移整族流量、族级锁死、停用/启用整族；父编辑包含族档位、族级“特权”下拉和父层共享配置；成员入口进入子账户管理子页面，复用主列表列和普通账户操作，子账户同类操作（含特供、清理运行状态、人工隔离）只作用于自身；成员页右上角“添加账户”（API Key + 调度参数），最后一个子账户删除时连带删除父账户；子账户无克隆、无名称编辑，首列显示 Key 掩码；父删除整族确认。数据层边界：账户列表始终是真实接口数据；单 Key 创建与多 Key 选“多账户”始终走真实创建/批量创建接口；只有族行（父行、成员、父编辑、族级操作）与多 Key 选“父子账户”在后端落地前由开发态族行夹具承接，P5 替换为真实接口时界面与保存流程不变。父编辑的父层共享配置表单已按 §13.4 落地（2026-12-12）：代理与标签平铺，其余四张折叠摘要卡复用账户编辑的字段组件与选项加载器，保存前按条件合并弹出一次确认。P5（2026-12-13）已删除上述开发态夹具，界面与保存流程保持不变、全部走真实接口。
3. **P2 数据与创建**：revision 47 表/列/索引/外键（含 `account_families.family_tier`、族级特权、`lock_enabled`）；`contracts` v33；`POST /accounts/batch` 增加 `relationMode`；父子事务创建；父名/子名校验；定向测试。
4. **P3 读面**：主列表父行聚合 + 子账户隐藏；`GET /account-families/{id}/members`（含 `apiKeyPreview`）；`POST /account-families/{id}/members`（API Key + 调度参数，最少保留一个子账户）；options/授权/批量等枚举面排除子账户；定向测试。
5. **P4 写面与排序**：父编辑上下文、`PATCH /account-families/{id}` 只写父层共享字段 + `familyTier` + 族级特权 + `lockEnabled` + fan-out + CAS；父行批量编辑/启停/删除端点；父行族级操作端点（lock/unlock、status、traffic-migration）；`DELETE /accounts/{id}` 最后成员 `familyDeleted` 语义；候选 SQL 与 `orderChainCandidateRowsForDispatch` 增加族级特权/族档位/族内特权复合排序键和族级锁死切换边界；子账户走普通账户写入口，store 层拒绝子账户修改父基线字段；jobs 父容器清理。
6. **P5 前端接入真实接口与复审（已完成 2026-12-13）**：删除 P1 开发态族行夹具（`accountFamilyMock.ts` / `accountFamilyMockApi.ts` 及其单测），主列表族行、成员端点、父编辑、父行批量编辑/导出、族级操作、多 Key 选“父子账户”全部走真实接口与 `relationMode=family` 批量创建；父子混选批量编辑先按账户字段提交独立账户，再按父字段提交父账户；独立复审与影响面测试；文档同步；用户验收。
7. **P6（并入 P2/P3）**：v5 嵌套导入导出、逐族事务和六域契约已前置到 P2/P3，不再单列；族授权不在此阶段，按 §0/§10.2 明确不支持。
8. **1.1（另立）**：父测试/重置、公开面 `my-accounts`、族级筛选/运行态 overlay。父账户进入调度不在任何版本计划中。

## 16. 文档同步清单

已同步（2026-12-12）：本文；[functions/README](README.md)；[AI 账户多 key 退役与批量多账户创建设计](AI账户多key退役与批量多账户创建设计.md) 指针；[待办与阻塞事项](../待办与阻塞事项.md) T338。P4 后端完成（2026-12-13）同批补充：[架构总览](../architecture/架构总览.md) 核心关系、[核心功能设计](核心功能设计.md) AI 账户管理、[接口契约与权限矩阵](接口契约与权限矩阵.md) 父详情/PATCH/删除/族级操作/批量编辑/列表父行/筛选导出。P5 前端接真实接口（2026-12-13）同批更新：本文 §15/§16 与 T338；前端实现位置与真实接口边界见下。

P5 前端已接真实接口（2026-12-13）：开发态族行夹具 `accountFamilyMock.ts` / `accountFamilyMockApi.ts` 及其单测已删除，账户页不再有示例族或接口接管。主列表父行来自 `GET /accounts` 的 `rowType=family` 行；成员页经 `GET /account-families/{id}/members` 读取真实子账户；父详情/编辑、族级特权/锁死/启停/整族迁出、父行批量编辑/启停/删除/导出全部走 `account-families` 端点；多 Key 选“父子账户”走 `POST /accounts/batch` + `relationMode=family`。子账户是真实 `accounts` 行，编辑/测试/余额/单账户迁移/删除复用普通账户链路；成员页操作后刷新成员列表与父行聚合（`refreshAccountMutationRows` 的成员分支）。成员页不提供行选择，列排序在页面内完成（`accountFamilyMemberSort.ts`）。

- 父层共享配置实现位置：详情 ↔ 表单 ↔ `shared` 的转换、校验、变化与连接类判定、保存前确认在 `accountFamilySharedConfig.ts`；协议候选、模型目录、代理池、标签、映射候选的加载在 `useAccountFamilyEdit.ts`；界面在 `AccountFamilyEditModal.vue` 与 `AccountFamilyProbeSection.vue`。父编辑外壳复用账户编辑的标题栏与「常用配置 / 高级配置」折叠卡，隐藏父不支持字段（API Key、并发/RPM、锁死配置、余额查询、说明），调度参数卡只保留族档位与族级特权；「策略与模型」卡承载账号模型别名、服务等级/思考级别覆盖。
- 子账户编辑的父基线只读：`AccountEditModal.vue` 的子账户模式（`familyMember`）与 `accountBaselineReadonly.ts`；Base URL、模型策略、策略与模型、到期只读。子账户专属字段（Key、状态、调度参数、锁死配置、余额查询配置、说明）保持可编辑。
- 父行批量编辑：父子混选时先按账户字段提交独立账户批量编辑，保存后再打开父账户批量编辑；父账户走 `POST /account-families/batch-update`（最多 100 个父目标，`shared` 按字段合并到各父现有 canonical，版本冲突/已删除进 `skipped`），父 ID 不写 `accounts/batch-update`。批量停用/删除确认框点名父行会连同全部子账户执行。

实施同批同步：

- `docs/architecture/架构总览.md`：账户模型新增 `account_families`（含 `family_tier`、族级特权、`lock_enabled`）/`accounts.family_id`，明确“父容器不是调度实体，族档位参与候选复合排序、族级锁死约束族内切换，但不引入二级派发”。
- `docs/functions/接口契约与权限矩阵.md`：`POST /accounts/batch` 的 `relationMode`、父编辑/成员/删除端点、父行族级操作端点、父编辑 `familyTier`/族级特权/`lockEnabled` 字段、子账户写保护。
- `docs/functions/核心功能设计.md`、`AI账户错误语义与状态变更边界.md`：父行聚合状态、父编辑 fan-out、族级特权/族档位/族内特权复合排序、子账户 Base URL 只读、族删除/清理边界。
- `docs/architecture/frontend/README.md` 与账户页面文档：关系选择、父行族档位、子账户管理子页面、父编辑族档位与族级特权、删除确认。
- `docs/develop/测试与验证说明.md`：族创建/列表/编辑/删除/枚举面/回滚的定向验证。
- 账户导入导出、授权、批量编辑、流量迁移、分组统计文档：子账户排除、导出警告、分组统计按 Key 计。
- jobs 保留期清理文档：子账户清敏并解除关联后删除已软删的空父容器。
- `docs/deploy/部署指南.md`、`docker/single-server/README.md`、`docs/deploy/linux/README.md`：revision 47 与 `contracts.BusinessSchemaVersion` v33。
- `backend-go/shared/contracts/business_schema.go`：`account_families` 表（含 `family_tier`、族级特权、`lock_enabled`）、`accounts.family_id`、`BusinessSchemaVersion` v33。
- `docs/待办与阻塞事项.md` T338：实施完成后删除（已随 2026-12-13 `v2026.12.13` 发布销账）。
