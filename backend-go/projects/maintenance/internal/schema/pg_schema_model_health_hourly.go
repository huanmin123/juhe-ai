package schema

// ModelHealthHourlyStatement is shared by bootstrap and revision 56.
var ModelHealthHourlyStatement = PGStatement{
	SchemaName: "juhe_business",
	Source:     "account-model-health-hourly",
	SQL: `CREATE TABLE IF NOT EXISTS account_model_health_hourly (
      account_id text NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
      client_model text NOT NULL,
      client_endpoint_family text NOT NULL,
      final_upstream_model text NOT NULL,
      upstream_endpoint_mode text NOT NULL,
      stat_hour text NOT NULL,
      last_checked_at timestamptz,
      check_status text CHECK (check_status IN ('success', 'failure')),
      last_success_at timestamptz,
      reason_code text,
      reason text,
      CHECK ((last_checked_at IS NULL) = (check_status IS NULL)),
      CHECK (last_checked_at IS NOT NULL OR last_success_at IS NOT NULL),
      PRIMARY KEY (account_id, client_model, stat_hour, client_endpoint_family, final_upstream_model, upstream_endpoint_mode)
    )`,
}

var ModelHealthHourlyIndexStatement = PGStatement{
	SchemaName: "juhe_business",
	Source:     "account-model-health-hourly-index",
	SQL: `CREATE INDEX IF NOT EXISTS idx_account_model_health_hourly_hour
      ON account_model_health_hourly(stat_hour)`,
}
