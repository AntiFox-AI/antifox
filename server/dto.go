package server

import (
	"encoding/json"
	"strconv"
	"time"

	"antifox/db"
	"antifox/traffic"
)

// DTO/serialization layer: each handler emits EXACTLY the frontend's spec shapes
// (antifox/web/src/lib/types.ts). These reshape db package structs so the
// internal DB model never leaks over the API. The db structs and the frontend are
// the canonical contracts; this file maps one onto the other.

func i64s(v int64) string { return strconv.FormatInt(v, 10) }

func rfc3339(t time.Time) string { return t.Format(time.RFC3339) }

// rawString stringifies a json.RawMessage, returning "" for empty/nil so omitempty
// fields drop out.
func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	return string(raw)
}

// ---- Task (frontend "Task") ---- created_at as RFC3339, plus a derived status.
type TaskDTO struct {
	ID             string        `json:"id"`
	ExplorationID  int64         `json:"exploration_id"`
	Name           string        `json:"name"` // 简短任务名/目标；空=回退 #id·描述
	Description    string        `json:"description"`
	Goal           string        `json:"goal"`
	Status         string        `json:"status"` // created | running | paused | done | failed
	CreatedAt      string        `json:"created_at"`
	CreatedUnix    int64         `json:"created_unix"`       // created_at as unix seconds (for run-duration calc)
	CompletedAt    string        `json:"completed_at"`       // RFC3339 finish time (done/failed); "" if unfinished
	CompletedUnix  int64         `json:"completed_unix"`     // completed_at as unix seconds (0 if unfinished)
	LastActivity   int64         `json:"last_activity_unix"` // unix seconds of the last activity (0 if none)
	Paused         bool          `json:"paused"`
	Tokens         TokenTotalDTO `json:"tokens"` // whole-task token consumption
	GoalsTotal     int           `json:"goals_total"`
	GoalsMet       int           `json:"goals_met"`
	LLMProfileID   *int64        `json:"llm_profile_id,omitempty"` // LLM profile used for this task; nil = default
	TimeoutSeconds int           `json:"timeout_seconds"`          // 任务级超时(秒);0=不限时。供编辑回填。
	Egress         string        `json:"egress,omitempty"`         // 出口代理:''=跟随全局|'direct'=直连|'proxy'=走全局代理
	AntiPot        bool          `json:"antipot"`                  // 反pot 对抗:worker 跑一次性 Docker 沙箱(出口锁死)，防目标反制
}

// SandboxStatusDTO powers the UI "where is the worker executing" indicator: for an
// anti-pot task it reports whether a disposable sandbox is live + its details.
type SandboxStatusDTO struct {
	AntiPot     bool   `json:"antipot"`      // task runs in anti-pot mode
	Active      bool   `json:"active"`       // a sandbox container is currently up
	Starting    bool   `json:"starting"`     // a sandbox container is currently pulling/starting
	Sealed      bool   `json:"sealed"`       // L3 egress firewall active
	Image       string `json:"image"`        // sandbox image
	Container   string `json:"container"`    // sandbox container name
	TargetCount int    `json:"target_count"` // authorized egress target count
	StartedUnix int64  `json:"started_unix"` // sandbox start time (unix; 0 if none)
	// 反pot MCP 执行位置:contained=该任务的 MCP 跑在隔离容器(入网关 netns、出口
	// 锁死、内存限额);否则宿主机执行。让用户清楚"MCP 在哪执行"。
	MCPContained bool   `json:"mcp_contained"` // anti-pot + 配了 antipot_mcp_image → MCP 入隔离容器
	MCPImage     string `json:"mcp_image"`     // 隔离 MCP 运行时镜像("" = 未配置 = 宿主执行)
}

// TokenTotalDTO is a whole-task (all agents) token aggregate.
type TokenTotalDTO struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
}

func tokenTotalDTO(u db.TokenUsage) TokenTotalDTO {
	return TokenTotalDTO{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
	}
}

func taskDTO(t *Task, status string) TaskDTO {
	return TaskDTO{
		ID:             t.ID,
		ExplorationID:  t.ExpID,
		Name:           t.Name,
		Description:    t.Description,
		Goal:           t.Goal,
		Status:         status,
		CreatedAt:      rfc3339(time.Unix(t.CreatedAt, 0)),
		CreatedUnix:    t.CreatedAt,
		CompletedAt:    completedRFC(t.CompletedAt),
		CompletedUnix:  t.CompletedAt,
		Paused:         t.Paused,
		LLMProfileID:   t.LLMProfileID,
		TimeoutSeconds: t.TimeoutSeconds,
		Egress:         t.Egress,
		AntiPot:        t.AntiPot,
	}
}

// completedRFC renders a unix completion time as RFC3339, or "" when unset (0).
func completedRFC(unix int64) string {
	if unix == 0 {
		return ""
	}
	return rfc3339(time.Unix(unix, 0))
}

// ---- TrafficExchange (frontend "TrafficExchange") ---- ts as RFC3339.
type TrafficExchangeDTO struct {
	ID          string `json:"id"`
	TS          string `json:"ts"`
	Host        string `json:"host"`
	Method      string `json:"method"`
	URL         string `json:"url"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	RespLen     int    `json:"resp_len"`
	// MatchSnippet is the highlighted body excerpt when the page was filtered by a
	// 正文 keyword (\x01/\x02 wrap the hit); empty otherwise.
	MatchSnippet string `json:"match_snippet,omitempty"`
}

func trafficDTOs(ex []traffic.ExchangeMeta) []TrafficExchangeDTO {
	out := make([]TrafficExchangeDTO, 0, len(ex))
	for _, e := range ex {
		out = append(out, TrafficExchangeDTO{
			ID:          e.ID,
			TS:          rfc3339(time.Unix(e.TS, 0)),
			Host:        e.Host,
			Method:      e.Method,
			URL:         e.URL,
			Status:      e.Status,
			ContentType: e.ContentType,
			RespLen:     e.RespLen,
		})
	}
	return out
}

// ---- TaskNode (frontend "TaskNode") — frontier, intents, exploration graph nodes ----

type TaskNodeDTO struct {
	ID       string `json:"id"`
	Type     string `json:"type"` // db Node.Kind
	Payload  string `json:"payload,omitempty"`
	Priority int    `json:"priority"`
	State    string `json:"state"`
	Origin   string `json:"origin"`
	TS       string `json:"ts"`
}

func taskNodeDTO(n *db.Node) TaskNodeDTO {
	return TaskNodeDTO{
		ID:       i64s(n.ID),
		Type:     n.Kind,
		Payload:  rawString(n.Payload),
		Priority: n.Priority,
		State:    n.State,
		Origin:   n.Origin,
		TS:       rfc3339(n.CreatedAt),
	}
}

func taskNodeDTOs(in []*db.Node) []TaskNodeDTO {
	out := make([]TaskNodeDTO, 0, len(in))
	for _, n := range in {
		out = append(out, taskNodeDTO(n))
	}
	return out
}

// ---- Edge (frontend "Edge") — exploration edges and asset edges ----

type EdgeDTO struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
	Rel string `json:"rel"`
}

func edgeDTO(e db.Edge) EdgeDTO {
	return EdgeDTO{Src: i64s(e.From), Dst: i64s(e.To), Rel: e.Rel}
}

func edgeDTOs(in []db.Edge) []EdgeDTO {
	out := make([]EdgeDTO, 0, len(in))
	for _, e := range in {
		out = append(out, edgeDTO(e))
	}
	return out
}

// ---- Finding (frontend "Finding") ----

type FindingDTO struct {
	ID              string `json:"id"`
	NodeID          string `json:"node_id,omitempty"` // canonical finding key (exploration node id); used for enrichment
	VulnClass       string `json:"vulnclass"`
	Severity        string `json:"severity"`
	Summary         string `json:"summary"`
	Evidence        string `json:"evidence"`
	IntentID        string `json:"intent_id,omitempty"`
	ParamID         string `json:"param_id,omitempty"`
	TaskID          string `json:"task_id,omitempty"`
	TaskDescription string `json:"task_description,omitempty"`
	TS              string `json:"ts"`
	// enrichment summary (merged from finding_enrichment for list display)
	EnrName       string  `json:"enr_name,omitempty"`
	EnrTarget     string  `json:"enr_target,omitempty"`
	Status        string  `json:"status,omitempty"` // open|confirmed|fixed|false_positive|ignored
	Enriched      bool    `json:"enriched,omitempty"`
	CVSSScore     float64 `json:"cvss_score,omitempty"`     // 富化后的 CVSS 分值（列表直接显示）
	EvidenceCount int     `json:"evidence_count,omitempty"` // 证据截图数量（列表显示"证据 N 张"）
	TrafficCount  int     `json:"traffic_count,omitempty"`  // 关联流量条数（列表显示"关联流量 N 条"）
}

// findingPayload mirrors the JSON written by the worker's report_finding tool
// (agent/tools.go addFinding): {vulnclass, severity, summary, evidence:{by,poc}}.
type findingPayload struct {
	VulnClass string          `json:"vulnclass"`
	Severity  string          `json:"severity"`
	Summary   string          `json:"summary"`
	Evidence  json.RawMessage `json:"evidence"`
}

func findingDTO(n *db.Node) FindingDTO {
	var p findingPayload
	_ = json.Unmarshal(n.Payload, &p)
	return FindingDTO{
		ID:        i64s(n.ID),
		NodeID:    i64s(n.ID), // task view: the node IS the finding
		VulnClass: p.VulnClass,
		Severity:  p.Severity,
		Summary:   p.Summary,
		Evidence:  rawString(p.Evidence),
		TS:        rfc3339(n.CreatedAt),
	}
}

// findingDTOsForTask converts a task's finding nodes to DTOs, stamping each with
// the owning task's id/description so the global 发现 page can group across tasks.
func findingDTOsForTask(t *Task, in []*db.Node) []FindingDTO {
	out := make([]FindingDTO, 0, len(in))
	for _, n := range in {
		d := findingDTO(n)
		d.TaskID = t.ID
		d.TaskDescription = t.Description
		out = append(out, d)
	}
	return out
}

// findingFromDB converts a standalone DBFinding row to a FindingDTO. task_id and
// task_description are empty when the originating task has been deleted (NULL).
func findingFromDB(f *db.DBFinding) FindingDTO {
	d := FindingDTO{
		ID:        i64s(f.ID),
		VulnClass: f.VulnClass,
		Severity:  f.Severity,
		Summary:   f.Summary,
		Evidence:  f.Evidence,
		TS:        rfc3339(f.CreatedAt),
	}
	if f.TaskID != nil {
		d.TaskID = i64s(*f.TaskID)
		d.TaskDescription = f.TaskDescription
	}
	if f.NodeID != nil {
		d.NodeID = i64s(*f.NodeID) // global view: standalone row → its exploration node id
		d.IntentID = ""            // node_id is the finding node, not the intent; keep IntentID empty
	}
	return d
}

// ---- Activity (frontend "Activity") ----

type ActivityDTO struct {
	Seq       int64  `json:"seq"`                 // db Activity.ID
	IntentID  string `json:"intent_id,omitempty"` // db NodeID
	Worker    string `json:"worker"`
	TS        string `json:"ts"` // db CreatedAt
	Kind      string `json:"kind"`
	Tool      string `json:"tool,omitempty"`
	ToolUseID string `json:"tool_use_id,omitempty"`
	IsError   bool   `json:"is_error"`
	Summary   string `json:"summary"`
	Detail    string `json:"detail,omitempty"`
	// token usage (set only on kind='result'); used for per-session token totals.
	InputTokens      *int `json:"input_tokens,omitempty"`
	OutputTokens     *int `json:"output_tokens,omitempty"`
	CacheReadTokens  *int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int `json:"cache_write_tokens,omitempty"`
}

func activityDTO(a db.Activity) ActivityDTO {
	intent := ""
	if a.NodeID != nil {
		intent = i64s(*a.NodeID)
	}
	return ActivityDTO{
		Seq:              a.ID,
		IntentID:         intent,
		Worker:           a.Worker,
		TS:               rfc3339(a.CreatedAt),
		Kind:             a.Kind,
		Tool:             a.Tool,
		ToolUseID:        a.ToolUseID,
		IsError:          a.IsError,
		Summary:          a.Summary,
		Detail:           a.Detail, // list endpoint leaves this empty (lazy)
		InputTokens:      a.InputTokens,
		OutputTokens:     a.OutputTokens,
		CacheReadTokens:  a.CacheReadTokens,
		CacheWriteTokens: a.CacheWriteTokens,
	}
}

func activityDTOs(in []db.Activity) []ActivityDTO {
	out := make([]ActivityDTO, 0, len(in))
	for _, a := range in {
		out = append(out, activityDTO(a))
	}
	return out
}

// ---- Agent (frontend "Agent") — string id ----

type AgentDTO struct {
	ID               string `json:"id"`
	Key              string `json:"key"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	Role             string `json:"role"`
	Builtin          bool   `json:"builtin"`
	Enabled          bool   `json:"enabled"`
	MaxTurns         int    `json:"max_turns"`
	RunSecs          int    `json:"run_seconds"`
	WebSearch        bool   `json:"web_search"`
	InteractiveShell bool   `json:"interactive_shell"`
	LLMProfileID     int64  `json:"llm_profile_id"` // 分级绑定；0=用全局激活配置
	// binding counts (populated only by the list endpoint) — shown on agent cards.
	McpCount   int `json:"mcp_count"`
	SkillCount int `json:"skill_count"`
	ToolCount  int `json:"tool_count"`
}

func agentDTO(a *db.Agent) AgentDTO {
	return AgentDTO{
		ID:               i64s(a.ID),
		Key:              a.Key,
		Name:             a.Name,
		Description:      a.Description,
		Role:             a.Role,
		Builtin:          a.Builtin,
		Enabled:          a.Enabled,
		MaxTurns:         a.MaxTurns,
		RunSecs:          a.RunSecs,
		WebSearch:        a.WebSearch,
		InteractiveShell: a.InteractiveShell,
		LLMProfileID:     a.LLMProfileID,
	}
}

func agentDTOs(in []*db.Agent) []AgentDTO {
	out := make([]AgentDTO, 0, len(in))
	for _, a := range in {
		out = append(out, agentDTO(a))
	}
	return out
}

// ---- LLMProfile (frontend "LLMProfile") — string id ----

type LLMProfileDTO struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	Format           string  `json:"format"`
	BaseURL          string  `json:"base_url,omitempty"`
	Proxy            string  `json:"proxy,omitempty"`
	Model            string  `json:"model"`
	APIKeyHint       string  `json:"api_key_hint,omitempty"`
	RatePerSecond    float64 `json:"rate_per_second"`
	RatePerMinute    float64 `json:"rate_per_minute"`
	ContextWindowK   int     `json:"context_window_k"`
	ReasoningEffort  string  `json:"reasoning_effort"`
	IsDefault        bool    `json:"is_default"`
	Priority         int     `json:"priority"`
	PoolExclude      bool    `json:"pool_exclude"`
	SessionHeaderKey string  `json:"session_header_key,omitempty"`
}

func llmProfileDTO(p *db.LLMProfile) LLMProfileDTO {
	return LLMProfileDTO{
		ID:               i64s(p.ID),
		Name:             p.Name,
		Format:           p.Format,
		BaseURL:          p.BaseURL,
		Proxy:            p.Proxy,
		Model:            p.Model,
		APIKeyHint:       p.APIKeyHint,
		RatePerSecond:    p.RatePerSecond,
		RatePerMinute:    p.RatePerMinute,
		ContextWindowK:   p.ContextWindowK,
		ReasoningEffort:  p.ReasoningEffort,
		IsDefault:        p.IsDefault,
		Priority:         p.Priority,
		PoolExclude:      p.PoolExclude,
		SessionHeaderKey: p.SessionHeaderKey,
	}
}

func llmProfileDTOs(in []*db.LLMProfile) []LLMProfileDTO {
	out := make([]LLMProfileDTO, 0, len(in))
	for _, p := range in {
		out = append(out, llmProfileDTO(p))
	}
	return out
}

// idStrings formats a slice of int64 ids as strings (for visibility agent ids).
func idStrings(in []int64) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		out = append(out, i64s(v))
	}
	return out
}
