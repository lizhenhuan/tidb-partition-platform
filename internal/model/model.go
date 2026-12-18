package model

type Config struct {
	ID            int64  `json:"id"`
	ClusterID     string `json:"cluster_id"`
	TableSchema   string `json:"table_schema"`
	TableName     string `json:"table_name"`
	RetentionDays int    `json:"partition_retention_days"`
	TimeKind      string `json:"time_kind"`
	Enabled       bool   `json:"enabled"`
	MaxDropPerRun int    `json:"max_drop_per_run"`
	Remark        string `json:"remark"`
	Version       int    `json:"version"`
	CreatedBy     string `json:"created_by"`
	CreatedAt     string `json:"created_at"`
	UpdatedBy     string `json:"updated_by"`
	UpdatedAt     string `json:"updated_at"`
}

type PartitionBound struct {
	Name    string `json:"name"`
	Lower   string `json:"lower_bound"`
	Upper   string `json:"upper_bound"`
	EstRows int64  `json:"est_rows"`
}

type Item struct {
	ID     int64 `json:"id"`
	PlanID int64 `json:"plan_id"`
	// Action: drop（清理过期分区）/ add（预建未来分区）
	Action         string           `json:"action"`
	TableSchema    string           `json:"table_schema"`
	TableName      string           `json:"table_name"`
	RetentionDays  int              `json:"retention_days"`
	CutoffTime     string           `json:"cutoff_time"`
	PartitionCount int              `json:"partition_count"`
	Partitions     []PartitionBound `json:"partitions"`
	SQLText        string           `json:"sql_text"`
	Status         string           `json:"status"`
	Note           string           `json:"note"`
	Error          string           `json:"error"`
	DurationMs     int64            `json:"duration_ms"`
}

// ActionOrDefault returns the item action, defaulting to drop for legacy rows.
func (it Item) ActionOrDefault() string {
	if it.Action == "" {
		return "drop"
	}
	return it.Action
}

type Plan struct {
	ID           int64  `json:"id"`
	PlanNo       string `json:"plan_no"`
	TriggerType  string `json:"trigger_type"`
	Mode         string `json:"mode"`
	Status       string `json:"status"`
	SnapshotHash string `json:"snapshot_hash"`
	Operator     string `json:"operator"`
	CreatedAt    string `json:"created_at"`
	ConfirmedAt  string `json:"confirmed_at"`
	FinishedAt   string `json:"finished_at"`
	Error        string `json:"error"`
	Items        []Item `json:"items,omitempty"`
}

type ExecutionLog struct {
	ID                 int64  `json:"id"`
	PlanType           string `json:"plan_type"`
	PlanID             int64  `json:"plan_id"`
	ItemID             int64  `json:"item_id"`
	TriggerType        string `json:"trigger_type"`
	TableSchema        string `json:"table_schema"`
	TableName          string `json:"table_name"`
	SQLText            string `json:"sql_text"`
	Status             string `json:"status"`
	AffectedPartitions int    `json:"affected_partitions"`
	Error              string `json:"error"`
	DurationMs         int64  `json:"duration_ms"`
	CreatedAt          string `json:"created_at"`
}

type AuditLog struct {
	ID        int64  `json:"id"`
	Actor     string `json:"actor"`
	Action    string `json:"action"`
	Target    string `json:"target"`
	Detail    string `json:"detail"`
	CreatedAt string `json:"created_at"`
}

type ScheduleConfig struct {
	CronExpr  string `json:"cron_expr"`
	Timezone  string `json:"timezone"`
	Mode      string `json:"mode"`
	Enabled   bool   `json:"enabled"`
	UpdatedBy string `json:"updated_by"`
	UpdatedAt string `json:"updated_at"`
	NextRun   string `json:"next_run,omitempty"`
}

type User struct {
	ID           int64  `json:"id"`
	Username     string `json:"username"`
	PasswordHash string `json:"-"`
	Role         string `json:"role"`
	DisplayName  string `json:"display_name"`
	Enabled      bool   `json:"enabled"`
}

type Overview struct {
	ConfigCount  int            `json:"config_count"`
	EnabledCount int            `json:"enabled_count"`
	PendingPlans int            `json:"pending_plans"`
	PlanCount    int            `json:"plan_count"`
	LastPlan     *Plan          `json:"last_plan"`
	RecentPlans  []Plan         `json:"recent_plans"`
	RecentLogs   []ExecutionLog `json:"recent_logs"`
}

type PrecreatePartitionBound struct {
	Name  string `json:"name"`
	Lower string `json:"lower_bound"`
	Upper string `json:"upper_bound"`
}

type PrecreateItem struct {
	ID                int64                     `json:"id"`
	PlanID            int64                     `json:"plan_id"`
	TableSchema       string                    `json:"table_schema"`
	TableName         string                    `json:"table_name"`
	PartitionMethod   string                    `json:"partition_method"`
	TimeKind          string                    `json:"time_kind"`
	PartitionInterval string                    `json:"partition_interval"`
	TargetDate        string                    `json:"target_date"`
	BaseUpperBound    string                    `json:"base_upper_bound"`
	PartitionCount    int                       `json:"partition_count"`
	Partitions        []PrecreatePartitionBound `json:"partitions"`
	SQLText           string                    `json:"sql_text"`
	Status            string                    `json:"status"`
	Note              string                    `json:"note"`
	Error             string                    `json:"error"`
	DurationMs        int64                     `json:"duration_ms"`
}

type PrecreatePlan struct {
	ID              int64           `json:"id"`
	PlanNo          string          `json:"plan_no"`
	TriggerType     string          `json:"trigger_type"`
	Status          string          `json:"status"`
	TargetDate      string          `json:"target_date"`
	SelectedSchemas []string        `json:"selected_schemas"`
	SnapshotHash    string          `json:"snapshot_hash"`
	Operator        string          `json:"operator"`
	ConfirmedBy     string          `json:"confirmed_by"`
	CreatedAt       string          `json:"created_at"`
	ConfirmedAt     string          `json:"confirmed_at"`
	FinishedAt      string          `json:"finished_at"`
	Error           string          `json:"error"`
	Items           []PrecreateItem `json:"items,omitempty"`
}
