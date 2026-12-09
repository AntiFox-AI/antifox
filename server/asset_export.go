package server

// GET /api/assets/export — 把当前空间的资产导出成 Excel（每类资产一张表）。
//
// 为什么放在服务端而不是前端拼：资产动辄数万行（本空间 4.4 万），前端分页拉
// 会打几百个请求；服务端一次分页扫库、直接产出 xlsx 更稳。
//
// 查询参数：
//   - type：只导出某一类（root_domain/ip/subdomain/service/endpoint/app），缺省=全部
//   - company_id：只导出某家企业的资产
//   - dsl：与列表页同一套 DSL 过滤（导出"当前筛选结果"）
//   - task_id：只导出某任务相关的资产

import (
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"antifox/db"
)

const assetExportPageSize = 2000

func (s *Server) exportAssets(w http.ResponseWriter, r *http.Request) {
	as := s.assetStore(r)
	if as == nil {
		writeErr(w, 503, "数据库不可用")
		return
	}
	spaceID := requestSpaceID(r)
	q := r.URL.Query()
	typ := strings.TrimSpace(q.Get("type"))
	dsl := strings.TrimSpace(q.Get("dsl"))
	companyID, _ := strconv.ParseInt(q.Get("company_id"), 10, 64)
	taskID, _ := strconv.ParseInt(q.Get("task_id"), 10, 64)

	// 收集资产：按过滤条件分页扫，最多 20 万行（再大就该用离线导出工具了）。
	const maxRows = 200000
	assets := make([]*db.Asset, 0, 4096)
	for offset := 0; ; offset += assetExportPageSize {
		var (
			page []*db.Asset
			err  error
		)
		switch {
		case dsl != "":
			page, err = as.QueryDSL(dsl, typ, assetExportPageSize, offset)
		case companyID > 0:
			page, err = as.QueryByCompany(companyID, typ, assetExportPageSize+offset)
			// QueryByCompany 只支持 limit，不支持 offset：一次拉全后截断。
			if err == nil {
				if offset < len(page) {
					page = page[offset:]
				} else {
					page = nil
				}
				if len(page) > assetExportPageSize {
					page = page[:assetExportPageSize]
				}
			}
		case taskID > 0:
			page, err = as.QueryByTask(taskID, typ, assetExportPageSize+offset)
			if err == nil {
				if offset < len(page) {
					page = page[offset:]
				} else {
					page = nil
				}
				if len(page) > assetExportPageSize {
					page = page[:assetExportPageSize]
				}
			}
		default:
			page, err = as.QueryAll(assetExportPageSize, offset)
		}
		if err != nil {
			writeErr(w, 500, "读取资产失败: "+err.Error())
			return
		}
		if len(page) == 0 {
			break
		}
		assets = append(assets, page...)
		if len(assets) >= maxRows {
			log.Printf("[assets-export] 空间 %d 触发 %d 行上限，已截断", spaceID, maxRows)
			break
		}
		if dsl == "" && companyID == 0 && taskID == 0 && len(page) < assetExportPageSize {
			break
		}
		if (companyID > 0 || taskID > 0) && len(page) < assetExportPageSize {
			break
		}
	}

	// 企业名映射（导出里把 company_id 翻成人能看的企业名）。
	companies := map[int64]string{}
	if comps, err := as.Companies().ListCompanies(); err == nil {
		for _, c := range comps {
			companies[c.ID] = c.Name
		}
	} else {
		log.Printf("[assets-export] 读取企业列表失败（企业列将显示 id）: %v", err)
	}

	sheets := buildAssetExport(assets, companies)
	if typ != "" {
		// 单类型导出只保留对应那张表。
		for _, def := range assetSheetOrder {
			if def.Type != typ {
				continue
			}
			for _, sh := range sheets {
				if sh.Name == def.Title {
					sheets = []xlsxSheet{sh}
				}
			}
		}
	}
	data, err := buildXLSX(sheets)
	if err != nil {
		writeErr(w, 500, "生成 Excel 失败: "+err.Error())
		return
	}

	filename := fmt.Sprintf("资产清单-空间%d-%s.xlsx", spaceID, time.Now().Format("20060102-1504"))
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q; filename*=UTF-8''%s", "assets.xlsx", url.PathEscape(filename)))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if _, err := w.Write(data); err != nil {
		log.Printf("[assets-export] 写出失败: %v", err)
		return
	}
	s.auditAssetExport(r, len(assets))
}

func (s *Server) auditAssetExport(r *http.Request, rows int) {
	if s.m == nil || s.m.pg == nil {
		return
	}
	s.m.pg.RecordAudit(auditActor(r), "asset", "export", "success", clientIP(r),
		fmt.Sprintf("导出资产 Excel：%d 行", rows), map[string]any{"rows": rows, "space_id": requestSpaceID(r)})
}
