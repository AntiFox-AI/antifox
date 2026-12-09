package server

import (
	"antifox/agent"
	"antifox/db"
	actool "antifox/engine/tool"
	"context"
	"encoding/json"
)

// Research tools manage durable application data only. Their owning space comes
// from execution context; neither model arguments nor a global active task select it.
func (s *Server) researchTools() []actool.CoreTool {
	recordSchema := objSchema(map[string]any{
		"id":       map[string]any{"type": "integer", "description": "更新时的记录ID"},
		"revision": map[string]any{"type": "integer", "description": "更新须使用检索到的当前revision，冲突后重新读取"},
		"kind":     map[string]any{"type": "string", "enum": []string{"clue", "chain", "finding", "asset", "endpoint", "parameter"}, "description": "线索=待验证方向；chain=半条链(已有/缺失条件与下一步)；finding=已证实发现；其余为被引用的资产锚点"},
		"title":    strParam("研究记录标题"), "content": strParam("完整内容、上下文和待解问题"), "status": strParam("open/blocked/done等研究状态"),
		"epistemic": map[string]any{"type": "string", "enum": []string{"hypothesis", "observed", "verified"}, "description": "明确区分模型假设、观测事实和已验证结论，存储本身不构成验证"},
		"context":   map[string]any{"type": "object"}, "conditions": map[string]any{"type": "object", "description": "verified/missing等已具备和缺失条件"},
		"blocked_by": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
			"description": "【阻塞条件】缺什么外部条件才能继续：凭据/token、出口IP、IPv6能力、第三方API key、需人工授权。这类条件不具备时怎么试都没用，规划者会挂起不动。例：[需住宅出口IP当前出口被封, 需OTX API key]"},
		"remaining": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
			"description": "【进度欠账】当前任务还没干完的活：剩余N个/24未测、剩余1314个根域未查。这类本该立刻接着干。判断口诀：换个时间自己就能干的写这里；干不了要等外部资源的写 blocked_by。"},
		"attempts":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "尝试内容、结果与证据引用，保留失败尝试"},
		"next_steps":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"source_task_id": map[string]any{"type": "integer"}, "source_node_id": map[string]any{"type": "integer"}, "source_asset_id": map[string]any{"type": "integer"},
	}, "kind", "title", "content", "epistemic")
	save := wrTool("save_research", "新增或按ID及revision更新当前空间的跨任务结论：线索、半成品攻击链（conditions/attempts/next_steps）、已证实发现及其资产锚点；任务结束后仍保留。任务过程性事实/笔记不要写入。", recordSchema, func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
		sid := agent.SpaceFromContext(ctx)
		if sid <= 0 {
			return actool.Errorf("research space required"), nil
		}
		var rec db.ResearchRecord
		if e := json.Unmarshal(in, &rec); e != nil {
			return actool.Errorf(e.Error()), nil
		}
		// 引用清洗：source_task/node/asset 必须是本空间的对象，否则 db 层会整条拒绝
		// （ErrSpaceMismatch）。对 agent 来说那是"结论丢失"，比"引用不准"代价大得多——
		// 实测 worker 传过一个异空间 asset id，结果整条半条链没落库。这里把不合规的
		// 引用置空并继续保存，同时在返回里明确告知，让模型知道引用被丢掉而不是静默成功。
		dropped := s.dropForeignReferences(sid, &rec)
		var out *db.ResearchRecord
		var e error
		if rec.ID > 0 {
			out, e = s.m.pg.UpdateRecord(sid, rec.ID, &rec)
		} else {
			out, e = s.m.pg.CreateRecord(sid, &rec)
		}
		if e != nil {
			return actool.Errorf(e.Error()), nil
		}
		if len(dropped) > 0 {
			return actool.Text(recordResultJSON(map[string]any{
				"record":             out,
				"dropped_references": dropped,
				"hint":               "这些引用不属于当前空间，已被置空；记录本身已保存。请用本空间的 id，或干脆不传引用。",
			})), nil
		}
		if out == nil {
			return actool.Errorf("record not found in this space"), nil
		}
		return jsonResult(out)
	})
	list := roTool("list_research",
		"检索当前空间已有的可复用结论（线索/半条链/发现/资产锚点），**默认返回短卡**（≤220 字：标题+首句+还缺什么/还差多少）。"+
			"要某条完整正文用 id 单取，或传 full=true。继续研究前先按 kind/关键词看未完成内容，不跨空间检索。",
		objSchema(map[string]any{
			"kind":   strParam("可选记录类型"),
			"status": strParam("可选状态"),
			"q":      strParam("标题或全文搜索"),
			"id":     map[string]any{"type": "integer"},
			"limit":  map[string]any{"type": "integer"},
			"offset": map[string]any{"type": "integer"},
			"full":   map[string]any{"type": "boolean", "description": "true=返回完整 content（很占上下文，仅确定要看全文时用）"},
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			sid := agent.SpaceFromContext(ctx)
			if sid <= 0 {
				return actool.Errorf("research space required"), nil
			}
			var q struct {
				ID              int64
				Kind, Status, Q string
				Limit, Offset   int
				Full            bool
			}
			if e := json.Unmarshal(in, &q); e != nil {
				return actool.Errorf(e.Error()), nil
			}
			if q.ID > 0 {
				out, e := s.m.pg.GetRecord(sid, q.ID)
				if e != nil {
					return actool.Errorf(e.Error()), nil
				}
				return jsonResult(out)
			}
			page, e := s.m.pg.ListRecords(sid, db.RecordFilter{Kind: q.Kind, Status: q.Status, Search: q.Q, Limit: q.Limit, Offset: q.Offset})
			if e != nil {
				return actool.Errorf(e.Error()), nil
			}
			if q.Full {
				return jsonResult(page)
			}
			// 默认短卡：实测完整正文平均 22K 字符、最大 230K，是最大的上下文开销来源。
			cards := make([]map[string]any, 0, len(page.Items))
			for _, r := range page.Items {
				c := map[string]any{
					"id": r.ID, "kind": r.Kind, "status": r.Status, "epistemic": r.Epistemic,
					"card": db.RecordCard(r), "revision": r.Revision,
				}
				if r.SourceTaskID != nil {
					c["source_task_id"] = *r.SourceTaskID
				}
				cards = append(cards, c)
			}
			return jsonResult(map[string]any{
				"total": page.Total, "limit": page.Limit, "offset": page.Offset,
				"items": cards,
				"note":  "默认短卡模式；要看某条完整正文用 id 单取，或传 full=true",
			})
		})
	link := wrTool("link_research", "关联当前空间两条研究记录，candidate仅表示候选关系；确有验证依据才标confirmed。", objSchema(map[string]any{"id": map[string]any{"type": "integer"}, "source_id": map[string]any{"type": "integer"}, "target_id": map[string]any{"type": "integer"}, "relation": strParam("关系名称，如supports、requires、derived_from"), "status": map[string]any{"type": "string", "enum": []string{"candidate", "confirmed", "rejected"}}, "description": strParam("关系依据、证据记录ID或尚缺条件")}, "source_id", "target_id", "relation"), func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
		sid := agent.SpaceFromContext(ctx)
		if sid <= 0 {
			return actool.Errorf("research space required"), nil
		}
		var rel db.Relation
		if e := json.Unmarshal(in, &rel); e != nil {
			return actool.Errorf(e.Error()), nil
		}
		var out *db.Relation
		var e error
		if rel.ID > 0 {
			out, e = s.m.pg.UpdateRelation(sid, rel.ID, &rel)
		} else {
			out, e = s.m.pg.CreateRelation(sid, &rel)
		}
		if e != nil {
			return actool.Errorf(e.Error()), nil
		}
		return jsonResult(out)
	})
	return []actool.CoreTool{save, list, link}
}

// dropForeignReferences 把不属于该空间的 source_task/node/asset 引用置空，
// 返回被丢掉的字段名。只碰引用字段，记录正文与结论一律保留。
func (s *Server) dropForeignReferences(sid int64, rec *db.ResearchRecord) []string {
	var dropped []string
	if rec.SourceTaskID != nil && !s.referenceExists(`SELECT EXISTS(SELECT 1 FROM tasks WHERE id=$1 AND space_id=$2 AND deleted_at IS NULL)`, *rec.SourceTaskID, sid) {
		rec.SourceTaskID = nil
		dropped = append(dropped, "source_task_id")
	}
	if rec.SourceNodeID != nil && !s.referenceExists(`SELECT EXISTS(SELECT 1 FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id WHERE n.id=$1 AND e.space_id=$2)`, *rec.SourceNodeID, sid) {
		rec.SourceNodeID = nil
		dropped = append(dropped, "source_node_id")
	}
	if rec.SourceAssetID != nil && !s.referenceExists(`SELECT EXISTS(SELECT 1 FROM assets WHERE id=$1 AND space_id=$2)`, *rec.SourceAssetID, sid) {
		rec.SourceAssetID = nil
		dropped = append(dropped, "source_asset_id")
	}
	return dropped
}

func (s *Server) referenceExists(query string, id, sid int64) bool {
	var ok bool
	if err := s.m.pg.QueryRow(query, id, sid).Scan(&ok); err != nil {
		return false // 查询失败按"不存在"处理：宁可丢引用，也别丢结论
	}
	return ok
}

func recordResultJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}
