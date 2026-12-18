package schema

import "strings"

// 本文件承载 account-list-projection 脏标记触发器组语句的形状自适应机制与
// revision 37 时点冻结文本（单源）。
//
// 用户裁决（2026-11-29，生产升级窗）：放弃 rev26→38 全途经的旧形状触发器
// 兼容，以当前 fresh 形状为基准。依据：语句级触发器对 0 行 UPDATE 也执行
// 函数体，「列集超出当前库」的任何形状文本装入旧形状库都是毒——生产实证
// 两次（fresh 文本缺 type 列、rev37-era 文本缺 rev37 才加的
// health_check_supported_model_id，均在 rev30 回写步骤 42703 中断），而
// 为每个途经时点冻结一层文本不可维护。
//
// 落地：pg_schema_business_tables.go 该语句的 DO 包装按 accounts 列形状五选一——
//   - account_type 在位（fresh bootstrap 库、revision 38 更名后到 rev39 前）：
//     执行 fresh 原文（语句内 verbatim 保留；revision 45 起 fresh 建表无
//     vendor_code，原文 ROW 比较同步去引用；revision 46 起 fresh 建表无
//     account_api_key_runtime_states，原文同步去 key 池触发器与函数，fresh 库
//     bootstrap 形状与 digest 不变）；
//   - account_type 缺席且 accounts 直连代理绑定列缺席（revision 51 删列后
//     的目标形状）：执行 DirtyTriggersStatementRev51SQL（在 Rev46 文本基础
//     上去掉直连列引用）；该臂必须先于 rev46 臂判定，否则 rev51 后仍命中
//     rev46 臂装回引用已删列的文本；
//   - account_type 缺席、vendor_code 缺席且 key 池运行态表缺席（revision 46
//     删表后的目标形状，fresh 库 upgrade 路径同形状）：执行
//     DirtyTriggersStatementRev46SQL（无 key 池触发器与函数，臂内附带卸载
//     残留函数）；
//   - account_type 缺席、vendor_code 缺席且 key 池运行态表在位（revision 45
//     存量形状，破坏相 DROP 之前的加法相途经形态）：执行
//     DirtyTriggersStatementRev45SQL（ROW 比较不再引用 vendor_code）；
//   - account_type 缺席且 vendor_code 在位且 health_check_supported_model_id
//     在位（revision 39-44 存量形状）：执行
//     DirtyTriggersStatementRev39SQL（该时点冻结文本仍引用 vendor_code，
//     与列在位的库自洽）；
//   - 其余（rev37 及更早旧形状库加法相）：只执行 dirtyTriggersShapeGuardMid
//     的触发器卸载 DROP 清单，不安装任何旧形状函数——升级停写窗内无业务
//     写入，触发器唯一受益者是增量投影；rev37 第 5 步（36→37 时点列集
//     自洽）与 rev38 第 5 步（fresh 单源）按各自时点重装；卸载期间 dirty
//     行缺失由发布窗尾灌全量 dirty 行兜底（投影管线按 dirty 行重算，现有
//     机制，见 jobs circuitstore listavailability 维护循环）。
//
// DirtyTriggersStatementLegacySQL 逐字冻结自 revision 37 交付时点（提交
// 73b1cb8b1）的 fresh DDL：ROW 比较引用 type 与 protocol_code/protocol_version，
// 该列集在 36→37 时点自洽（health_check_supported_model_id 等 rev37 新列由
// rev37 步骤先行加列）。它同时是 revision 37 迁移第 5 步的权威文本
// （accountconnector.dirtyTriggersStatementRev37SQL 单源指向本常量）；
// revision 38 起 fresh 文本与本常量保持有意分叉，不得互相同步。
const DirtyTriggersStatementLegacySQL = `
CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_accounts(
  p_account_ids text[],
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_now_ms bigint;
  v_prev_lock_timeout text := current_setting('lock_timeout', true);
BEGIN
  IF COALESCE(array_length(p_account_ids, 1), 0) = 0 THEN
    RETURN;
  END IF;
  -- 问题-0192：本函数是全部触发器隐式 dirty 写入的公共汇聚点，与所有应用侧
  -- dirty 写事务（Go advisorylock.AccountListDirty = 7001001）共用 advisory 锁，
  -- 使触发器路径也纳入 dirty 写串行化，消除与批量写事务的锁序死锁（40P01）。
  -- pg_advisory_xact_lock 事务级可重入：已持锁事务经触发器再次取锁无阻塞。
  -- 问题-0313 后续（PLAN-20261017T030349000Z）：仅本次 advisory 等待有界，
  -- 与 Go 侧 advisorylock.ListDirtyLockWaitTimeout 同口径 2s；包裹+恢复使宿主
  -- 事务其余锁等待行为不变（零外溢）。55P03 中止宿主事务——「触发变更提交
  -- ⇔ dirty 行写入」同生共死，不做捕获跳过（捕获=静默漂移，禁止）。
  PERFORM set_config('lock_timeout', '2s', true);
  PERFORM pg_advisory_xact_lock(7001001);
  PERFORM set_config('lock_timeout', COALESCE(v_prev_lock_timeout, '0'), true);
  v_now_ms := FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint;
  WITH requested_accounts AS (
    SELECT DISTINCT requested.account_id
    FROM unnest(p_account_ids) AS requested(account_id)
    WHERE account_id IS NOT NULL AND btrim(account_id) <> ''
  ), affected_accounts AS (
    SELECT DISTINCT accounts.id
    FROM accounts
    INNER JOIN requested_accounts
      ON accounts.id = requested_accounts.account_id
        OR accounts.authorization_instance_source_account_id = requested_accounts.account_id
  )
  INSERT INTO account_list_availability_dirty (
    account_id, viewer_system_account_id, generation, applied_generation, reason,
    available_at_ms, claim_token, claimed_by, claim_until_ms, attempt_count,
    created_at_ms, updated_at_ms
  )
  SELECT accounts.id, accounts.system_account_id,
    COALESCE((
      SELECT MAX(projections.source_generation)
      FROM account_list_availability_projections projections
      WHERE projections.account_id = accounts.id
    ), 0) + 1,
    0, left(p_reason, 128), v_now_ms, NULL, NULL, NULL, 0, v_now_ms, v_now_ms
  FROM affected_accounts
  INNER JOIN accounts ON accounts.id = affected_accounts.id
  ON CONFLICT (account_id) DO UPDATE SET
    viewer_system_account_id = excluded.viewer_system_account_id,
    generation = account_list_availability_dirty.generation + 1,
    reason = excluded.reason,
    available_at_ms = LEAST(account_list_availability_dirty.available_at_ms, excluded.available_at_ms),
    claim_token = NULL,
    claimed_by = NULL,
    claim_until_ms = NULL,
    updated_at_ms = excluded.updated_at_ms;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_account_family(
  p_account_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[p_account_id], p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_authorization_family(
  p_authorization_id text,
  p_resource_type text,
  p_resource_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id
    FROM accounts
    WHERE accounts.authorization_instance_authorization_id = p_authorization_id
       OR (
         p_resource_type = 'account'
         AND (accounts.id = p_resource_id OR accounts.authorization_instance_source_account_id = p_resource_id)
       )
  ), p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_group(
  p_group_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT group_accounts.account_id
    FROM group_accounts
    WHERE group_accounts.group_id = p_group_id
  ), p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_tag(
  p_tag_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT account_tag_bindings.account_id
    FROM account_tag_bindings
    WHERE account_tag_bindings.tag_id = p_tag_id
  ), p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_quota_crossing(
  p_scope_type text,
  p_scope_id text,
  p_period text,
  p_old_cost double precision,
  p_new_cost double precision
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF p_scope_type NOT IN ('account_authorization', 'account_authorization_team') THEN
    RETURN;
  END IF;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id
    FROM accounts
    INNER JOIN resource_authorizations authorizations
      ON authorizations.id = accounts.authorization_instance_authorization_id
    LEFT JOIN resource_authorization_grants team_grants
      ON p_scope_type = 'account_authorization_team'
      AND team_grants.resource_type = authorizations.resource_type
      AND team_grants.resource_id = authorizations.resource_id
      AND team_grants.grantee_type = 'team'
      AND team_grants.grantee_team_id = authorizations.effective_source_team_id
      AND team_grants.status = 'active'
      AND (team_grants.expires_at IS NULL OR team_grants.expires_at > to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'))
    WHERE ((
          p_scope_type = 'account_authorization'
          AND authorizations.id = p_scope_id
        ) OR (
          p_scope_type = 'account_authorization_team'
          AND accounts.id || ':' || authorizations.effective_source_team_id = p_scope_id
        ))
      -- revision 31 授权治理简化：授权额度（resource_authorizations.limits_json /
      -- resource_authorization_grants.limits_json）全链退役，授权 scope 的额度
      -- 投影收敛为 NULL（enabled 恒 false），授权来源永不触发配额越限脏标记；
      -- 函数与 team_grants JOIN 保留（api_key 域共用 mark_dirty_accounts 管道）。
      AND COALESCE((NULL::jsonb -> p_period ->> 'enabled')::boolean, false)
      AND (
        COALESCE(p_old_cost, 0) >= COALESCE((NULL::jsonb -> p_period ->> 'limit')::double precision, 0)
      ) IS DISTINCT FROM (
        COALESCE(p_new_cost, 0) >= COALESCE((NULL::jsonb -> p_period ->> 'limit')::double precision, 0)
      )
  ), 'authorization_quota_' || p_period || '_crossed');
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_accounts_insert_dirty_statement_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_account_ids text[];
BEGIN
  SELECT array_agg(id) INTO v_account_ids FROM new_accounts;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(v_account_ids, 'account_fact_changed');
  RETURN NULL;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_accounts_update_dirty_statement_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_account_ids text[];
BEGIN
  SELECT array_agg(new_accounts.id) INTO v_account_ids
  FROM new_accounts
  INNER JOIN old_accounts USING (id)
  WHERE ROW(
    new_accounts.config_revision,
    new_accounts.system_account_id,
    new_accounts.vendor_code,
    new_accounts.connection_driver_code,
    new_accounts.oauth_type,
    new_accounts.protocol_code,
    new_accounts.protocol_version,
    new_accounts.name,
    new_accounts.type,
    new_accounts.status,
    new_accounts.proxy_profile_id,
    new_accounts.proxy_pool_id,
    new_accounts.concurrency_limit,
    new_accounts.rpm_limit,
    new_accounts.priority,
    new_accounts.super_priority_enabled,
    new_accounts.fallback_enabled,
    new_accounts.schedulable,
    new_accounts.availability_schedule_json,
    new_accounts.availability_schedule_next_check_at,
    new_accounts.notes,
    new_accounts.account_expires_at,
    new_accounts.cooldown_until,
    new_accounts.last_error_code,
    new_accounts.last_error_message,
    new_accounts.last_error_trace_id,
    new_accounts.cooldown_retest_failure_count,
    new_accounts.cooldown_retest_observation_started_at,
    new_accounts.cooldown_retest_last_at,
    new_accounts.cooldown_retest_last_status_code,
    new_accounts.temporary_unavailable_continuous_probe_enabled,
    new_accounts.expedited_recovery_enabled,
    new_accounts.health_check_connection_id,
    new_accounts.health_check_supported_model_id,
    new_accounts.health_check_endpoint_mode,
    new_accounts.last_health_check_at,
    new_accounts.next_health_check_at,
    new_accounts.last_health_success_at,
    new_accounts.health_check_failure_count,
    new_accounts.health_check_failure_started_at,
    new_accounts.last_health_check_status_code,
    new_accounts.last_health_check_error_code,
    new_accounts.last_health_check_error_message,
    new_accounts.last_health_check_trace_id,
    new_accounts.stream_failure_count,
    new_accounts.stream_failure_window_started_at,
    new_accounts.balance_query_enabled,
    new_accounts.balance_query_config_json,
    new_accounts.balance_query_next_refresh_at,
    new_accounts.authorization_instance_source_account_id,
    new_accounts.authorization_instance_authorization_id,
    new_accounts.authorization_instance_owner_system_account_id,
    new_accounts.deleted_at
  ) IS DISTINCT FROM ROW(
    old_accounts.config_revision,
    old_accounts.system_account_id,
    old_accounts.vendor_code,
    old_accounts.connection_driver_code,
    old_accounts.oauth_type,
    old_accounts.protocol_code,
    old_accounts.protocol_version,
    old_accounts.name,
    old_accounts.type,
    old_accounts.status,
    old_accounts.proxy_profile_id,
    old_accounts.proxy_pool_id,
    old_accounts.concurrency_limit,
    old_accounts.rpm_limit,
    old_accounts.priority,
    old_accounts.super_priority_enabled,
    old_accounts.fallback_enabled,
    old_accounts.schedulable,
    old_accounts.availability_schedule_json,
    old_accounts.availability_schedule_next_check_at,
    old_accounts.notes,
    old_accounts.account_expires_at,
    old_accounts.cooldown_until,
    old_accounts.last_error_code,
    old_accounts.last_error_message,
    old_accounts.last_error_trace_id,
    old_accounts.cooldown_retest_failure_count,
    old_accounts.cooldown_retest_observation_started_at,
    old_accounts.cooldown_retest_last_at,
    old_accounts.cooldown_retest_last_status_code,
    old_accounts.temporary_unavailable_continuous_probe_enabled,
    old_accounts.expedited_recovery_enabled,
    old_accounts.health_check_connection_id,
    old_accounts.health_check_supported_model_id,
    old_accounts.health_check_endpoint_mode,
    old_accounts.last_health_check_at,
    old_accounts.next_health_check_at,
    old_accounts.last_health_success_at,
    old_accounts.health_check_failure_count,
    old_accounts.health_check_failure_started_at,
    old_accounts.last_health_check_status_code,
    old_accounts.last_health_check_error_code,
    old_accounts.last_health_check_error_message,
    old_accounts.last_health_check_trace_id,
    old_accounts.stream_failure_count,
    old_accounts.stream_failure_window_started_at,
    old_accounts.balance_query_enabled,
    old_accounts.balance_query_config_json,
    old_accounts.balance_query_next_refresh_at,
    old_accounts.authorization_instance_source_account_id,
    old_accounts.authorization_instance_authorization_id,
    old_accounts.authorization_instance_owner_system_account_id,
    old_accounts.deleted_at
  );
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(v_account_ids, 'account_fact_changed');
  RETURN NULL;
END;
$function$;

/**
 * Usage traffic updates last_used_at continuously. It is a displayed/sorted
 * telemetry value, not an availability decision, so update that projection
 * column in place instead of making the whole viewer unavailable for every
 * gateway request.
 */
CREATE OR REPLACE FUNCTION account_list_availability_accounts_last_used_projection_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  UPDATE account_list_availability_projections projections
  SET last_used_at_sort_key = NEW.last_used_at,
      payload_json = CASE
        WHEN NEW.last_used_at IS NULL THEN (projections.payload_json::jsonb - 'lastUsedAt')::text
        ELSE jsonb_set(
          projections.payload_json::jsonb,
          '{lastUsedAt}',
          to_jsonb(NEW.last_used_at),
          true
        )::text
      END
  WHERE projections.account_id = NEW.id;
  RETURN NEW;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_authorizations_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(
      NEW.id, NEW.resource_type, NEW.resource_id, 'authorization_fact_changed'
    );
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(
      OLD.id, OLD.resource_type, OLD.resource_id, 'authorization_fact_changed'
    );
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_authorization_sources_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(NEW.authorization_id, '', '', 'authorization_source_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(OLD.authorization_id, '', '', 'authorization_source_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_authorization_grants_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' AND NEW.grantee_type = 'team' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
      SELECT accounts.id
      FROM accounts
      INNER JOIN resource_authorizations authorizations
        ON authorizations.id = accounts.authorization_instance_authorization_id
      WHERE authorizations.resource_type = NEW.resource_type
        AND authorizations.resource_id = NEW.resource_id
        AND authorizations.effective_source_team_id = NEW.grantee_team_id
    ), 'authorization_team_grant_changed');
  END IF;
  IF TG_OP <> 'INSERT' AND OLD.grantee_type = 'team' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
      SELECT accounts.id
      FROM accounts
      INNER JOIN resource_authorizations authorizations
        ON authorizations.id = accounts.authorization_instance_authorization_id
      WHERE authorizations.resource_type = OLD.resource_type
        AND authorizations.resource_id = OLD.resource_id
        AND authorizations.effective_source_team_id = OLD.grantee_team_id
    ), 'authorization_team_grant_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_group_accounts_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[NEW.account_id], 'group_binding_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[OLD.account_id], 'group_binding_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_groups_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_group(COALESCE(NEW.id, OLD.id), 'group_fact_changed');
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_tag_bindings_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[NEW.account_id], 'tag_binding_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[OLD.account_id], 'tag_binding_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_tags_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_tag(NEW.id, 'tag_fact_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_tag(OLD.id, 'tag_fact_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_runtime_state_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[COALESCE(NEW.account_id, OLD.account_id)], 'api_key_runtime_changed');
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_circuit_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_account_family(COALESCE(NEW.account_id, OLD.account_id), 'circuit_changed');
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_system_account_health_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  INSERT INTO account_list_availability_projection_viewer_health (
    viewer_system_account_id, projection_count, oldest_projected_at,
    next_transition_at, is_current, updated_at
  ) VALUES (NEW.id, 0, NULL, NULL, 1, to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'))
  ON CONFLICT(viewer_system_account_id) DO NOTHING;
  RETURN NEW;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_projection_delete_health_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  INSERT INTO account_list_availability_projection_viewer_health (
    viewer_system_account_id, projection_count, oldest_projected_at,
    next_transition_at, is_current, updated_at
  ) VALUES (OLD.viewer_system_account_id, 0, NULL, NULL, 0, to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'))
  ON CONFLICT(viewer_system_account_id) DO UPDATE SET
    is_current = 0,
    updated_at = excluded.updated_at;
  RETURN OLD;
END;
$function$;

DROP TRIGGER IF EXISTS account_list_availability_accounts_insert ON accounts;
CREATE TRIGGER account_list_availability_accounts_insert
AFTER INSERT ON accounts
REFERENCING NEW TABLE AS new_accounts
FOR EACH STATEMENT EXECUTE FUNCTION account_list_availability_accounts_insert_dirty_statement_trigger();
DROP TRIGGER IF EXISTS account_list_availability_accounts_update ON accounts;
CREATE TRIGGER account_list_availability_accounts_update
AFTER UPDATE ON accounts
REFERENCING OLD TABLE AS old_accounts NEW TABLE AS new_accounts
FOR EACH STATEMENT EXECUTE FUNCTION account_list_availability_accounts_update_dirty_statement_trigger();
DROP TRIGGER IF EXISTS account_list_availability_accounts_last_used ON accounts;
CREATE TRIGGER account_list_availability_accounts_last_used
AFTER UPDATE OF last_used_at ON accounts
FOR EACH ROW EXECUTE FUNCTION account_list_availability_accounts_last_used_projection_trigger();
DROP TRIGGER IF EXISTS account_list_availability_authorizations ON resource_authorizations;
CREATE TRIGGER account_list_availability_authorizations
AFTER INSERT OR UPDATE OR DELETE ON resource_authorizations
FOR EACH ROW EXECUTE FUNCTION account_list_availability_authorizations_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_authorization_sources ON resource_authorization_sources;
CREATE TRIGGER account_list_availability_authorization_sources
AFTER INSERT OR UPDATE OR DELETE ON resource_authorization_sources
FOR EACH ROW EXECUTE FUNCTION account_list_availability_authorization_sources_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_authorization_grants ON resource_authorization_grants;
CREATE TRIGGER account_list_availability_authorization_grants
AFTER INSERT OR UPDATE OR DELETE ON resource_authorization_grants
FOR EACH ROW EXECUTE FUNCTION account_list_availability_authorization_grants_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_group_accounts ON group_accounts;
CREATE TRIGGER account_list_availability_group_accounts
AFTER INSERT OR UPDATE OR DELETE ON group_accounts
FOR EACH ROW EXECUTE FUNCTION account_list_availability_group_accounts_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_groups ON groups;
CREATE TRIGGER account_list_availability_groups
AFTER UPDATE OR DELETE ON groups
FOR EACH ROW EXECUTE FUNCTION account_list_availability_groups_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_tag_bindings ON account_tag_bindings;
CREATE TRIGGER account_list_availability_tag_bindings
AFTER INSERT OR UPDATE OR DELETE ON account_tag_bindings
FOR EACH ROW EXECUTE FUNCTION account_list_availability_tag_bindings_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_tags ON account_tags;
CREATE TRIGGER account_list_availability_tags
AFTER UPDATE OR DELETE ON account_tags
FOR EACH ROW EXECUTE FUNCTION account_list_availability_tags_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_api_key_runtime ON account_api_key_runtime_states;
CREATE TRIGGER account_list_availability_api_key_runtime
AFTER INSERT OR UPDATE OR DELETE ON account_api_key_runtime_states
FOR EACH ROW EXECUTE FUNCTION account_list_availability_runtime_state_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_circuits ON account_circuit_incidents;
CREATE TRIGGER account_list_availability_circuits
AFTER INSERT OR UPDATE OR DELETE ON account_circuit_incidents
FOR EACH ROW EXECUTE FUNCTION account_list_availability_circuit_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_system_account_health ON system_accounts;
CREATE TRIGGER account_list_availability_system_account_health
AFTER INSERT ON system_accounts
FOR EACH ROW EXECUTE FUNCTION account_list_availability_system_account_health_trigger();
DROP TRIGGER IF EXISTS account_list_availability_projection_delete_health ON account_list_availability_projections;
CREATE TRIGGER account_list_availability_projection_delete_health
AFTER DELETE ON account_list_availability_projections
FOR EACH ROW EXECUTE FUNCTION account_list_availability_projection_delete_health_trigger();
-- PLAN-20261017T035500000Z：proxy_profiles 的 dirty 触发器扇出为结构性纯
-- churn（投影管线构建/写入/读链零 proxy 消费，取证见计划），移除定义并对
-- 存量库幂等清理；J3a 探测回写不再标脏。
DROP TRIGGER IF EXISTS account_list_availability_proxies ON proxy_profiles;
DROP FUNCTION IF EXISTS juhe_business.account_list_availability_proxy_dirty_trigger();
DROP FUNCTION IF EXISTS juhe_business.account_list_availability_mark_dirty_proxy(text, text);
`

// DO 包装头尾：外层标签用 $shape_guard$，避免与语句体内 $function$ 嵌套冲突。
// plpgsql 对分支内 utility 语句不做先行动语义校验，未走分支引用的函数/表
// 不阻止块编译；分支内语句运行时按序执行（IF 分支由 fresh 库与更名后升级
// 路径覆盖；ELSE 卸载分支由 rev26→36 途经路径覆盖，升级矩阵以 616fece76
// rev26 形状夹具与 HEAD fresh 夹具钉住两条路径）。
const dirtyTriggersShapeGuardHead = `DO $shape_guard$
BEGIN
  IF EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
      AND column_name = 'account_type'
  ) THEN
`

// DirtyTriggersShapeGuardRev51Head 是 DO 块中 revision 51 臂的判定头：
// account_type 缺席且 accounts 直连代理绑定列缺席（revision 51 已 DROP）时
// 安装 DirtyTriggersStatementRev51SQL。判定必须先于 rev46 臂——rev46 臂仅
// 探 vendor_code 缺席与 key 池运行态表缺席，rev51 后两者同样成立，若先落
// rev46 臂会把仍引用已删直连列的文本装回库。导出供迁移包 guard 顺序测试
// 定位。
const DirtyTriggersShapeGuardRev51Head = `
  ELSIF NOT EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
      AND column_name = 'proxy_profile_id'
  ) THEN
`

// dirtyTriggersShapeGuardRev46Head 是 DO 块中 revision 46 臂的判定头：
// account_type 缺席（revision 39 已 DROP）、vendor_code 缺席（revision 45 已
// DROP）且 account_api_key_runtime_states 缺席（revision 46 破坏相已 DROP，
// to_regclass 双探针之一）时安装 DirtyTriggersStatementRev46SQL。判定必须先
// 于 rev45 臂——rev46 后存量库若先落 rev45 臂会执行 CREATE TRIGGER
// account_list_availability_api_key_runtime ON account_api_key_runtime_states，
// 表已不存在直接 42P01 中断 ensure。rev45 存量库（key 池运行态表仍在位）跳过
// 本臂走 rev45 臂；rev39-44 存量库（vendor_code 在位）跳过前两臂。
const dirtyTriggersShapeGuardRev46Head = `
  ELSIF NOT EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
      AND column_name = 'vendor_code'
  ) AND to_regclass('juhe_business.account_api_key_runtime_states') IS NULL THEN
`

// dirtyTriggersShapeGuardRev45Head 是 DO 块中 revision 45 臂的判定头：
// account_type 缺席（revision 39 已 DROP）且 vendor_code 缺席（revision 45
// 已 DROP）时安装 DirtyTriggersStatementRev45SQL。判定必须先于 rev39 臂——
// rev45 后存量库若先落 rev39 臂会装回仍引用 vendor_code 的毒文本。rev39-44
// 存量库（vendor_code 在位）跳过本臂；rev37 及更早旧形状库（vendor_code 在
// 位、health 列缺席）仍走末臂卸载分支。
const dirtyTriggersShapeGuardRev45Head = `
  ELSIF NOT EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
      AND column_name = 'vendor_code'
  ) THEN
`

// ELSE 分支 = 旧形状库触发器卸载清单（放弃途经兼容，见文件头用户裁决）。
// 只 DROP 触发器、不 DROP 函数：卸载后旧形状函数体成为死代码（无触发器
// 引用即不会被执行），由 rev37 第 5 步 / rev38 第 5 步以自洽形状覆盖；
// 全部 IF EXISTS 幂等，重复执行零副作用。
const dirtyTriggersShapeGuardMid = `
  ELSE
    DROP TRIGGER IF EXISTS account_list_availability_accounts_insert ON accounts;
    DROP TRIGGER IF EXISTS account_list_availability_accounts_update ON accounts;
    DROP TRIGGER IF EXISTS account_list_availability_accounts_last_used ON accounts;
    DROP TRIGGER IF EXISTS account_list_availability_authorizations ON resource_authorizations;
    DROP TRIGGER IF EXISTS account_list_availability_authorization_sources ON resource_authorization_sources;
    DROP TRIGGER IF EXISTS account_list_availability_authorization_grants ON resource_authorization_grants;
    DROP TRIGGER IF EXISTS account_list_availability_group_accounts ON group_accounts;
    DROP TRIGGER IF EXISTS account_list_availability_groups ON groups;
    DROP TRIGGER IF EXISTS account_list_availability_tag_bindings ON account_tag_bindings;
    DROP TRIGGER IF EXISTS account_list_availability_tags ON account_tags;
    DROP TRIGGER IF EXISTS account_list_availability_api_key_runtime ON account_api_key_runtime_states;
    DROP TRIGGER IF EXISTS account_list_availability_circuits ON account_circuit_incidents;
    DROP TRIGGER IF EXISTS account_list_availability_system_account_health ON system_accounts;
    DROP TRIGGER IF EXISTS account_list_availability_projection_delete_health ON account_list_availability_projections;
    DROP TRIGGER IF EXISTS account_list_availability_proxies ON proxy_profiles;
`

const dirtyTriggersShapeGuardTail = `
  END IF;
END
$shape_guard$`

// DirtyTriggersStatementRev39SQL 是 revision 39（account-type-dimension-
// retirement）目标形状的账户列表可用性脏标记触发器组最终文本：ROW 比较不再
// 引用 account_type / oauth_type（accounts 四列已退役），其余列集与 revision
// 38 fresh 文本逐字一致。rev39 步骤在 DROP 列后的同一事务内以形状自适应
// 语句（account-list-projection-pg-dirty-triggers）第二臂安装本文本；文本在
// 该时点自洽（health_check_supported_model_id 等列均存在），不得回写
// revision 38 文本或与 DirtyTriggersStatementLegacySQL 互相同步。
const DirtyTriggersStatementRev39SQL = `
CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_accounts(
  p_account_ids text[],
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_now_ms bigint;
  v_prev_lock_timeout text := current_setting('lock_timeout', true);
BEGIN
  IF COALESCE(array_length(p_account_ids, 1), 0) = 0 THEN
    RETURN;
  END IF;
  -- 问题-0192：本函数是全部触发器隐式 dirty 写入的公共汇聚点，与所有应用侧
  -- dirty 写事务（Go advisorylock.AccountListDirty = 7001001）共用 advisory 锁，
  -- 使触发器路径也纳入 dirty 写串行化，消除与批量写事务的锁序死锁（40P01）。
  -- pg_advisory_xact_lock 事务级可重入：已持锁事务经触发器再次取锁无阻塞。
  -- 问题-0313 后续（PLAN-20261017T030349000Z）：仅本次 advisory 等待有界，
  -- 与 Go 侧 advisorylock.ListDirtyLockWaitTimeout 同口径 2s；包裹+恢复使宿主
  -- 事务其余锁等待行为不变（零外溢）。55P03 中止宿主事务——「触发变更提交
  -- ⇔ dirty 行写入」同生共死，不做捕获跳过（捕获=静默漂移，禁止）。
  PERFORM set_config('lock_timeout', '2s', true);
  PERFORM pg_advisory_xact_lock(7001001);
  PERFORM set_config('lock_timeout', COALESCE(v_prev_lock_timeout, '0'), true);
  v_now_ms := FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint;
  WITH requested_accounts AS (
    SELECT DISTINCT requested.account_id
    FROM unnest(p_account_ids) AS requested(account_id)
    WHERE account_id IS NOT NULL AND btrim(account_id) <> ''
  ), affected_accounts AS (
    SELECT DISTINCT accounts.id
    FROM accounts
    INNER JOIN requested_accounts
      ON accounts.id = requested_accounts.account_id
        OR accounts.authorization_instance_source_account_id = requested_accounts.account_id
  )
  INSERT INTO account_list_availability_dirty (
    account_id, viewer_system_account_id, generation, applied_generation, reason,
    available_at_ms, claim_token, claimed_by, claim_until_ms, attempt_count,
    created_at_ms, updated_at_ms
  )
  SELECT accounts.id, accounts.system_account_id,
    COALESCE((
      SELECT MAX(projections.source_generation)
      FROM account_list_availability_projections projections
      WHERE projections.account_id = accounts.id
    ), 0) + 1,
    0, left(p_reason, 128), v_now_ms, NULL, NULL, NULL, 0, v_now_ms, v_now_ms
  FROM affected_accounts
  INNER JOIN accounts ON accounts.id = affected_accounts.id
  ON CONFLICT (account_id) DO UPDATE SET
    viewer_system_account_id = excluded.viewer_system_account_id,
    generation = account_list_availability_dirty.generation + 1,
    reason = excluded.reason,
    available_at_ms = LEAST(account_list_availability_dirty.available_at_ms, excluded.available_at_ms),
    claim_token = NULL,
    claimed_by = NULL,
    claim_until_ms = NULL,
    updated_at_ms = excluded.updated_at_ms;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_account_family(
  p_account_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[p_account_id], p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_authorization_family(
  p_authorization_id text,
  p_resource_type text,
  p_resource_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id
    FROM accounts
    WHERE accounts.authorization_instance_authorization_id = p_authorization_id
       OR (
         p_resource_type = 'account'
         AND (accounts.id = p_resource_id OR accounts.authorization_instance_source_account_id = p_resource_id)
       )
  ), p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_group(
  p_group_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT group_accounts.account_id
    FROM group_accounts
    WHERE group_accounts.group_id = p_group_id
  ), p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_tag(
  p_tag_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT account_tag_bindings.account_id
    FROM account_tag_bindings
    WHERE account_tag_bindings.tag_id = p_tag_id
  ), p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_quota_crossing(
  p_scope_type text,
  p_scope_id text,
  p_period text,
  p_old_cost double precision,
  p_new_cost double precision
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF p_scope_type NOT IN ('account_authorization', 'account_authorization_team') THEN
    RETURN;
  END IF;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id
    FROM accounts
    INNER JOIN resource_authorizations authorizations
      ON authorizations.id = accounts.authorization_instance_authorization_id
    LEFT JOIN resource_authorization_grants team_grants
      ON p_scope_type = 'account_authorization_team'
      AND team_grants.resource_type = authorizations.resource_type
      AND team_grants.resource_id = authorizations.resource_id
      AND team_grants.grantee_type = 'team'
      AND team_grants.grantee_team_id = authorizations.effective_source_team_id
      AND team_grants.status = 'active'
      AND (team_grants.expires_at IS NULL OR team_grants.expires_at > to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'))
    WHERE ((
          p_scope_type = 'account_authorization'
          AND authorizations.id = p_scope_id
        ) OR (
          p_scope_type = 'account_authorization_team'
          AND accounts.id || ':' || authorizations.effective_source_team_id = p_scope_id
        ))
      -- revision 31 授权治理简化：授权额度（resource_authorizations.limits_json /
      -- resource_authorization_grants.limits_json）全链退役，授权 scope 的额度
      -- 投影收敛为 NULL（enabled 恒 false），授权来源永不触发配额越限脏标记；
      -- 函数与 team_grants JOIN 保留（api_key 域共用 mark_dirty_accounts 管道）。
      AND COALESCE((NULL::jsonb -> p_period ->> 'enabled')::boolean, false)
      AND (
        COALESCE(p_old_cost, 0) >= COALESCE((NULL::jsonb -> p_period ->> 'limit')::double precision, 0)
      ) IS DISTINCT FROM (
        COALESCE(p_new_cost, 0) >= COALESCE((NULL::jsonb -> p_period ->> 'limit')::double precision, 0)
      )
  ), 'authorization_quota_' || p_period || '_crossed');
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_accounts_insert_dirty_statement_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_account_ids text[];
BEGIN
  SELECT array_agg(id) INTO v_account_ids FROM new_accounts;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(v_account_ids, 'account_fact_changed');
  RETURN NULL;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_accounts_update_dirty_statement_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_account_ids text[];
BEGIN
  SELECT array_agg(new_accounts.id) INTO v_account_ids
  FROM new_accounts
  INNER JOIN old_accounts USING (id)
  WHERE ROW(
    new_accounts.config_revision,
    new_accounts.system_account_id,
    new_accounts.vendor_code,
    new_accounts.connection_driver_code,
    new_accounts.name,
    new_accounts.status,
    new_accounts.proxy_profile_id,
    new_accounts.proxy_pool_id,
    new_accounts.concurrency_limit,
    new_accounts.rpm_limit,
    new_accounts.priority,
    new_accounts.super_priority_enabled,
    new_accounts.fallback_enabled,
    new_accounts.schedulable,
    new_accounts.availability_schedule_json,
    new_accounts.availability_schedule_next_check_at,
    new_accounts.notes,
    new_accounts.account_expires_at,
    new_accounts.cooldown_until,
    new_accounts.last_error_code,
    new_accounts.last_error_message,
    new_accounts.last_error_trace_id,
    new_accounts.cooldown_retest_failure_count,
    new_accounts.cooldown_retest_observation_started_at,
    new_accounts.cooldown_retest_last_at,
    new_accounts.cooldown_retest_last_status_code,
    new_accounts.temporary_unavailable_continuous_probe_enabled,
    new_accounts.expedited_recovery_enabled,
    new_accounts.health_check_connection_id,
    new_accounts.health_check_supported_model_id,
    new_accounts.health_check_endpoint_mode,
    new_accounts.last_health_check_at,
    new_accounts.next_health_check_at,
    new_accounts.last_health_success_at,
    new_accounts.health_check_failure_count,
    new_accounts.health_check_failure_started_at,
    new_accounts.last_health_check_status_code,
    new_accounts.last_health_check_error_code,
    new_accounts.last_health_check_error_message,
    new_accounts.last_health_check_trace_id,
    new_accounts.stream_failure_count,
    new_accounts.stream_failure_window_started_at,
    new_accounts.balance_query_enabled,
    new_accounts.balance_query_config_json,
    new_accounts.balance_query_next_refresh_at,
    new_accounts.authorization_instance_source_account_id,
    new_accounts.authorization_instance_authorization_id,
    new_accounts.authorization_instance_owner_system_account_id,
    new_accounts.deleted_at
  ) IS DISTINCT FROM ROW(
    old_accounts.config_revision,
    old_accounts.system_account_id,
    old_accounts.vendor_code,
    old_accounts.connection_driver_code,
    old_accounts.name,
    old_accounts.status,
    old_accounts.proxy_profile_id,
    old_accounts.proxy_pool_id,
    old_accounts.concurrency_limit,
    old_accounts.rpm_limit,
    old_accounts.priority,
    old_accounts.super_priority_enabled,
    old_accounts.fallback_enabled,
    old_accounts.schedulable,
    old_accounts.availability_schedule_json,
    old_accounts.availability_schedule_next_check_at,
    old_accounts.notes,
    old_accounts.account_expires_at,
    old_accounts.cooldown_until,
    old_accounts.last_error_code,
    old_accounts.last_error_message,
    old_accounts.last_error_trace_id,
    old_accounts.cooldown_retest_failure_count,
    old_accounts.cooldown_retest_observation_started_at,
    old_accounts.cooldown_retest_last_at,
    old_accounts.cooldown_retest_last_status_code,
    old_accounts.temporary_unavailable_continuous_probe_enabled,
    old_accounts.expedited_recovery_enabled,
    old_accounts.health_check_connection_id,
    old_accounts.health_check_supported_model_id,
    old_accounts.health_check_endpoint_mode,
    old_accounts.last_health_check_at,
    old_accounts.next_health_check_at,
    old_accounts.last_health_success_at,
    old_accounts.health_check_failure_count,
    old_accounts.health_check_failure_started_at,
    old_accounts.last_health_check_status_code,
    old_accounts.last_health_check_error_code,
    old_accounts.last_health_check_error_message,
    old_accounts.last_health_check_trace_id,
    old_accounts.stream_failure_count,
    old_accounts.stream_failure_window_started_at,
    old_accounts.balance_query_enabled,
    old_accounts.balance_query_config_json,
    old_accounts.balance_query_next_refresh_at,
    old_accounts.authorization_instance_source_account_id,
    old_accounts.authorization_instance_authorization_id,
    old_accounts.authorization_instance_owner_system_account_id,
    old_accounts.deleted_at
  );
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(v_account_ids, 'account_fact_changed');
  RETURN NULL;
END;
$function$;

/**
 * Usage traffic updates last_used_at continuously. It is a displayed/sorted
 * telemetry value, not an availability decision, so update that projection
 * column in place instead of making the whole viewer unavailable for every
 * gateway request.
 */
CREATE OR REPLACE FUNCTION account_list_availability_accounts_last_used_projection_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  UPDATE account_list_availability_projections projections
  SET last_used_at_sort_key = NEW.last_used_at,
      payload_json = CASE
        WHEN NEW.last_used_at IS NULL THEN (projections.payload_json::jsonb - 'lastUsedAt')::text
        ELSE jsonb_set(
          projections.payload_json::jsonb,
          '{lastUsedAt}',
          to_jsonb(NEW.last_used_at),
          true
        )::text
      END
  WHERE projections.account_id = NEW.id;
  RETURN NEW;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_authorizations_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(
      NEW.id, NEW.resource_type, NEW.resource_id, 'authorization_fact_changed'
    );
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(
      OLD.id, OLD.resource_type, OLD.resource_id, 'authorization_fact_changed'
    );
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_authorization_sources_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(NEW.authorization_id, '', '', 'authorization_source_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(OLD.authorization_id, '', '', 'authorization_source_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_authorization_grants_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' AND NEW.grantee_type = 'team' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
      SELECT accounts.id
      FROM accounts
      INNER JOIN resource_authorizations authorizations
        ON authorizations.id = accounts.authorization_instance_authorization_id
      WHERE authorizations.resource_type = NEW.resource_type
        AND authorizations.resource_id = NEW.resource_id
        AND authorizations.effective_source_team_id = NEW.grantee_team_id
    ), 'authorization_team_grant_changed');
  END IF;
  IF TG_OP <> 'INSERT' AND OLD.grantee_type = 'team' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
      SELECT accounts.id
      FROM accounts
      INNER JOIN resource_authorizations authorizations
        ON authorizations.id = accounts.authorization_instance_authorization_id
      WHERE authorizations.resource_type = OLD.resource_type
        AND authorizations.resource_id = OLD.resource_id
        AND authorizations.effective_source_team_id = OLD.grantee_team_id
    ), 'authorization_team_grant_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_group_accounts_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[NEW.account_id], 'group_binding_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[OLD.account_id], 'group_binding_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_groups_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_group(COALESCE(NEW.id, OLD.id), 'group_fact_changed');
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_tag_bindings_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[NEW.account_id], 'tag_binding_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[OLD.account_id], 'tag_binding_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_tags_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_tag(NEW.id, 'tag_fact_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_tag(OLD.id, 'tag_fact_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_runtime_state_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[COALESCE(NEW.account_id, OLD.account_id)], 'api_key_runtime_changed');
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_circuit_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_account_family(COALESCE(NEW.account_id, OLD.account_id), 'circuit_changed');
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_system_account_health_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  INSERT INTO account_list_availability_projection_viewer_health (
    viewer_system_account_id, projection_count, oldest_projected_at,
    next_transition_at, is_current, updated_at
  ) VALUES (NEW.id, 0, NULL, NULL, 1, to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'))
  ON CONFLICT(viewer_system_account_id) DO NOTHING;
  RETURN NEW;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_projection_delete_health_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  INSERT INTO account_list_availability_projection_viewer_health (
    viewer_system_account_id, projection_count, oldest_projected_at,
    next_transition_at, is_current, updated_at
  ) VALUES (OLD.viewer_system_account_id, 0, NULL, NULL, 0, to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'))
  ON CONFLICT(viewer_system_account_id) DO UPDATE SET
    is_current = 0,
    updated_at = excluded.updated_at;
  RETURN OLD;
END;
$function$;

DROP TRIGGER IF EXISTS account_list_availability_accounts_insert ON accounts;
CREATE TRIGGER account_list_availability_accounts_insert
AFTER INSERT ON accounts
REFERENCING NEW TABLE AS new_accounts
FOR EACH STATEMENT EXECUTE FUNCTION account_list_availability_accounts_insert_dirty_statement_trigger();
DROP TRIGGER IF EXISTS account_list_availability_accounts_update ON accounts;
CREATE TRIGGER account_list_availability_accounts_update
AFTER UPDATE ON accounts
REFERENCING OLD TABLE AS old_accounts NEW TABLE AS new_accounts
FOR EACH STATEMENT EXECUTE FUNCTION account_list_availability_accounts_update_dirty_statement_trigger();
DROP TRIGGER IF EXISTS account_list_availability_accounts_last_used ON accounts;
CREATE TRIGGER account_list_availability_accounts_last_used
AFTER UPDATE OF last_used_at ON accounts
FOR EACH ROW EXECUTE FUNCTION account_list_availability_accounts_last_used_projection_trigger();
DROP TRIGGER IF EXISTS account_list_availability_authorizations ON resource_authorizations;
CREATE TRIGGER account_list_availability_authorizations
AFTER INSERT OR UPDATE OR DELETE ON resource_authorizations
FOR EACH ROW EXECUTE FUNCTION account_list_availability_authorizations_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_authorization_sources ON resource_authorization_sources;
CREATE TRIGGER account_list_availability_authorization_sources
AFTER INSERT OR UPDATE OR DELETE ON resource_authorization_sources
FOR EACH ROW EXECUTE FUNCTION account_list_availability_authorization_sources_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_authorization_grants ON resource_authorization_grants;
CREATE TRIGGER account_list_availability_authorization_grants
AFTER INSERT OR UPDATE OR DELETE ON resource_authorization_grants
FOR EACH ROW EXECUTE FUNCTION account_list_availability_authorization_grants_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_group_accounts ON group_accounts;
CREATE TRIGGER account_list_availability_group_accounts
AFTER INSERT OR UPDATE OR DELETE ON group_accounts
FOR EACH ROW EXECUTE FUNCTION account_list_availability_group_accounts_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_groups ON groups;
CREATE TRIGGER account_list_availability_groups
AFTER UPDATE OR DELETE ON groups
FOR EACH ROW EXECUTE FUNCTION account_list_availability_groups_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_tag_bindings ON account_tag_bindings;
CREATE TRIGGER account_list_availability_tag_bindings
AFTER INSERT OR UPDATE OR DELETE ON account_tag_bindings
FOR EACH ROW EXECUTE FUNCTION account_list_availability_tag_bindings_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_tags ON account_tags;
CREATE TRIGGER account_list_availability_tags
AFTER UPDATE OR DELETE ON account_tags
FOR EACH ROW EXECUTE FUNCTION account_list_availability_tags_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_api_key_runtime ON account_api_key_runtime_states;
CREATE TRIGGER account_list_availability_api_key_runtime
AFTER INSERT OR UPDATE OR DELETE ON account_api_key_runtime_states
FOR EACH ROW EXECUTE FUNCTION account_list_availability_runtime_state_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_circuits ON account_circuit_incidents;
CREATE TRIGGER account_list_availability_circuits
AFTER INSERT OR UPDATE OR DELETE ON account_circuit_incidents
FOR EACH ROW EXECUTE FUNCTION account_list_availability_circuit_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_system_account_health ON system_accounts;
CREATE TRIGGER account_list_availability_system_account_health
AFTER INSERT ON system_accounts
FOR EACH ROW EXECUTE FUNCTION account_list_availability_system_account_health_trigger();
DROP TRIGGER IF EXISTS account_list_availability_projection_delete_health ON account_list_availability_projections;
CREATE TRIGGER account_list_availability_projection_delete_health
AFTER DELETE ON account_list_availability_projections
FOR EACH ROW EXECUTE FUNCTION account_list_availability_projection_delete_health_trigger();
-- PLAN-20261017T035500000Z：proxy_profiles 的 dirty 触发器扇出为结构性纯
-- churn（投影管线构建/写入/读链零 proxy 消费，取证见计划），移除定义并对
-- 存量库幂等清理；J3a 探测回写不再标脏。
DROP TRIGGER IF EXISTS account_list_availability_proxies ON proxy_profiles;
DROP FUNCTION IF EXISTS juhe_business.account_list_availability_proxy_dirty_trigger();
DROP FUNCTION IF EXISTS juhe_business.account_list_availability_mark_dirty_proxy(text, text);
`

// dirtyTriggersShapeGuardRev39Head 是三臂 DO 块中第二臂的判定头：account_type
// 缺席（revision 39 已 DROP）且 health_check_supported_model_id 在位（revision
// 37 起的新形状）时安装 DirtyTriggersStatementRev39SQL。rev37 及更早旧形状库
// （health 列缺席）仍走 ELSE 卸载分支，不安装任何旧形状文本。
const dirtyTriggersShapeGuardRev39Head = `
  ELSIF EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
      AND column_name = 'health_check_supported_model_id'
  ) THEN
`

// DirtyTriggersStatementRev45SQL 是 revision 45（accounts-vendor-code-drop，
// 账户列表模型系列筛选与 vendor_code 退役设计 §4.2）目标形状的账户列表可用
// 性脏标记触发器组最终文本：ROW 比较不再引用 vendor_code（列已退役，连接
// 身份唯一载体为 connection_driver_code），其余文本与
// DirtyTriggersStatementRev39SQL 逐字一致。由 Rev39SQL 单点运行时派生（删除
// 两行 ROW 比较），杜绝两份长文本手工漂移；rev45 步骤在 DROP vendor_code 后
// 的同一事务内以形状自适应语句（account-list-projection-pg-dirty-triggers）
// rev45 臂安装本文本。不得与 Rev39SQL/LegacySQL 互相同步。
var DirtyTriggersStatementRev45SQL = strings.ReplaceAll(
	strings.ReplaceAll(DirtyTriggersStatementRev39SQL,
		"\n    new_accounts.vendor_code,\n", "\n"),
	"\n    old_accounts.vendor_code,\n", "\n")

// dirtyTriggersStatementRev46RuntimeFunctionBlock / dirtyTriggersStatement-
// Rev46RuntimeTriggerBlock 是 revision 46 派生时从 Rev45SQL 原位删除的两段
// （逐字取自 Rev39SQL 冻结文本，不得改写）：key 池运行态触发器函数与
// account_list_availability_api_key_runtime 触发器随
// account_api_key_runtime_states 表退役（AI账户多key退役与批量多账户创建
// 设计 §7.3）。两段都以换行界定，删除后其余行间空行保持原样。
const dirtyTriggersStatementRev46RuntimeFunctionBlock = `
CREATE OR REPLACE FUNCTION account_list_availability_runtime_state_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[COALESCE(NEW.account_id, OLD.account_id)], 'api_key_runtime_changed');
  RETURN COALESCE(NEW, OLD);
END;
$function$;
`

const dirtyTriggersStatementRev46RuntimeTriggerBlock = `DROP TRIGGER IF EXISTS account_list_availability_api_key_runtime ON account_api_key_runtime_states;
CREATE TRIGGER account_list_availability_api_key_runtime
AFTER INSERT OR UPDATE OR DELETE ON account_api_key_runtime_states
FOR EACH ROW EXECUTE FUNCTION account_list_availability_runtime_state_dirty_trigger();
`

// DirtyTriggersStatementRev46SQL 是 revision 46（account-apikey-pool-retirement，
// AI账户多key退役与批量多账户创建设计 §7.3）目标形状的账户列表可用性脏标记
// 触发器组最终文本：与 Rev45SQL 相比去掉 key 池运行态触发器及其函数，并在
// 尾部附带卸载升级前残留的函数（破坏相 DROP TABLE 已让表上触发器随表消失，
// 函数成为无依赖死代码，IF EXISTS 幂等）。由 Rev45SQL 单点运行时派生（原位
// 删除两段 + 追加卸载行），杜绝三份长文本手工漂移；rev46 臂（key 池运行态表
// 缺席）安装本文本。不得与 Rev45SQL/Rev39SQL/LegacySQL 互相同步。
var DirtyTriggersStatementRev46SQL = strings.ReplaceAll(
	strings.ReplaceAll(DirtyTriggersStatementRev45SQL,
		dirtyTriggersStatementRev46RuntimeFunctionBlock, ""),
	dirtyTriggersStatementRev46RuntimeTriggerBlock, "") +
	"DROP FUNCTION IF EXISTS juhe_business.account_list_availability_runtime_state_dirty_trigger();\n"

// DirtyTriggersStatementRev51SQL 是 revision 51（直连代理绑定列退役）目标
// 形状的账户列表可用性脏标记触发器组最终文本：与 Rev46SQL 相比去掉
// accounts 直连代理绑定列在两段 ROW() 比较中的引用（列已 DROP，连接目标
// 仅由 proxy_pool_id 承载）。由 Rev46SQL 单点运行时派生（删除两行 ROW 比较），
// 杜绝长文本手工漂移；rev51 臂（直连列缺席）安装本文本。不得与
// Rev46SQL/Rev45SQL/Rev39SQL/LegacySQL 互相同步。
var DirtyTriggersStatementRev51SQL = strings.ReplaceAll(
	strings.ReplaceAll(DirtyTriggersStatementRev46SQL,
		"\n    new_accounts.proxy_profile_id,\n", "\n"),
	"\n    old_accounts.proxy_profile_id,\n", "\n")
