# 研究空间

研究空间是研究目标及其长期内容的所有者。进入侧栏「研究空间」可创建、编辑、进入或删除空间；任务、资产、发现、会话、知识库、流量和报告页面使用当前空间。空间切换会卸载页面内容与旧连接，重新加载所属数据。

## 使用

1. 新建空间，填写名称、目标、说明，点击进入。
2. 在工作台查看实际记录/任务统计、未完成链及候选关系；从此处或任务页面创建任务。
3. 研究记录**只收跨任务可复用的结论**：线索（clue）、半条链（chain）、发现（finding），以及它们指向的资产锚点（asset/endpoint/parameter）。任务过程里的 `fact`/`note`/`task`/`evidence` 留在任务图与证据层，不再镜像进空间；旧数据保留但标记为 `legacy`，默认列表与统计不显示（`?include_legacy=1` 可查）。
4. 半条链使用 `conditions`（例如 `verified` / `missing`）、`attempts`、`next_steps` 保存已有条件、缺失条件、失败尝试及后续动作。可反复更新并关联其他记录。
5. `epistemic` 分为 `hypothesis`、`observed`、`verified`；关系分为 `candidate`、`confirmed`、`rejected`。任务图里的连接归集为候选关系；保存数据不等于确认漏洞。
6. 删除任务会保留已归集研究记录、修订历史、关系和数字来源。任务截图证据通过空间记录文件接口继续访问。
7. 删除空间需要在界面输入空间全名。删除会停止其执行、移除数据库内容，并清理所属报告、证据、工作目录、记忆、会话转录和抓包文件；报告生成尚未完成或执行仍在退出时返回 409，可完成后重试。文件清理失败以 `file_cleanup_errors` 返回。

## 数据与迁移

数据库启动时执行幂等增量迁移。旧业务数据分配到 ID 1「历史研究空间」，旧任务节点及资产回填为长期记录；历史空间删除后重启不会重建。资产、企业及范围的唯一键包含空间，同名目标可在不同空间独立存在。

`DB.ForSpace(id)` 返回不可变作用域视图，共享连接池，不更改全局当前空间。记录与关系使用显式空间参数；关系的复合外键限制两端在同一空间。来源数字 ID 刻意不受任务删除级联影响，内部 `source_exploration_id` 由数据库从来源节点填充，用于准确清理所属转录。

任务产出归集由数据库触发器执行：资产/接口/参数、研究节点、失败/结果活动、截图证据，以及探索关系。自动归集保留完整原文；用户编辑后不被后续自动内容覆盖，最新源数据仍记录在 `context.latest_source`，修订历史保留旧版本。

每空间执行目录为 `<data>/spaces/<id>/`，包括工具输出、聊天会话、worker 记忆；新运行不自动注入旧全局记忆。旧转录仍按唯一 exploration/conversation ID 定位，API 先校验空间归属。抓包：历史空间使用 `<data>/traffic/`，其他空间使用 `<data>/traffic/_spaces/space-<id>/`，各自拥有 SQLite 索引、报文文件、CA 和 loopback MITM 监听器。

空间是应用数据与执行上下文的分区，并非 OS 容器隔离。当前实现不为每个空间创建 Docker 容器；平台级模型配置、工具定义、MCP 配置、RBAC 和系统设置仍共用。外部 MCP 服务自身的状态不由本功能自动分区。

## HTTP API

研究业务 API 必须携带 `X-Space-ID: <id>`。SSE、下载和图片支持 `?space_id=<id>`。明确的空间路径参数优先于头。缺空间返回 400，不存在空间/异空间对象返回 404，跨空间引用返回 400，过期记录 revision 返回 409。空间接口沿用 task 的读/写/删除权限。

| 接口 | 行为 |
| --- | --- |
| `GET/POST /api/spaces` | 列表/创建 |
| `GET/PUT/DELETE /api/spaces/{space}` | 查看/编辑/删除 |
| `GET /api/spaces/{space}/overview` | 真实数据统计、未完成链、候选关系、近期内容 |
| `GET/POST /api/spaces/{space}/records` | 按类型/状态/关键字分页检索，新增完整记录 |
| `GET/PUT/DELETE /api/spaces/{space}/records/{record}` | 详情、带 revision 更新、删除 |
| `GET /api/spaces/{space}/records/{record}/history` | 最近 200 条修订快照 |
| `GET /api/spaces/{space}/records/{record}/file` | 已归集截图证据文件，不依赖任务仍存在 |
| `GET/POST /api/spaces/{space}/relations` | 分页列关系/创建 |
| `PUT/DELETE /api/spaces/{space}/relations/{relation}` | 编辑/删除关系 |

前端保留当前空间 ID 到 localStorage，并同步跨标签页变化。后端从请求显式作用域及任务自身归属取值，不把 UI 的当前值当成全局变量。

研究 Agent 可绑定 `list_research`、`save_research`、`link_research` 三个应用数据管理工具。它们只能访问执行上下文指定的空间；更新必须携带当前 revision，冲突应重新检索再编辑。

## 验证与部署

```sh
# 常规回归（无PG时部分数据库测试会跳过）
go test ./...

# 完整PG回归：使用独立测试实例，勿指向业务库
ANTIFOX_PG_DSN='postgres://USER:PASSWORD@HOST:PORT/TEST_DB?sslmode=disable' go test ./... -count=1

# 并发抓包、代理及空间工作目录
go test -race ./traffic ./agent -run 'TestDeleteLegacy|TestSpace|TestResolveSpaceProxy|TestResearchDir|TestAgentResearchDir' -count=1

cd web
npm run build:static
```

部署需要重建后端及 `web/out` 静态页面，然后按现有部署方式重启 AntiFox。数据库迁移由新后端启动执行。启用迁移前应保留数据库和数据目录的同一时点备份；回退旧程序不应继续写入新空间数据。

当前工作台按分页获取完整记录后在浏览器筛选，超大空间首屏成本随记录数增长。来源 ID 编辑目前使用数字输入。集成测试使用 PostgreSQL 16；该测试镜像没有 pgvector，知识库向量相似度不属于本次通过项。
